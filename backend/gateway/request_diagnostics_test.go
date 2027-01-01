package gateway

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"
)

var requestIDPattern = regexp.MustCompile("^[0-9a-f]{32}$")

func TestRequestDiagnosticsKeepsHTTPResponsesAndRedactsFailureLog(t *testing.T) {
	var records bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&records, nil))
	router := gin.New()
	const build = "0123456789abcdef0123456789abcdef01234567"
	router.Use(observeHTTPRequests(build, func(event httpRequestFailure) {
		writeHTTPFailure(logger, event)
	}))
	router.GET("/pay/checkout/:trade_id", func(c *gin.Context) {
		c.JSON(http.StatusServiceUnavailable, gin.H{"code": "service_unavailable"})
	})
	router.POST("/api/v1/pay/info", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "waiting"})
	})
	router.GET("/api/merchant/v1/order", func(c *gin.Context) {
		c.Status(http.StatusUnauthorized)
	})

	const callerID = "probe-caller-provided-id"
	seen := make(map[string]bool)
	request := func(method, target string, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader("probe-request-body"))
		req.Host = "probe-buyer-host.example"
		req.RemoteAddr = "203.0.113.49:1234"
		req.Header.Add(requestIDHeader, callerID)
		req.Header.Add(requestIDHeader, "probe-second-untrusted-id")
		req.Header.Set("Authorization", "Bearer probe-authorization")
		req.Header.Set("Cookie", "test=probe-session")
		req.Header.Set("X-Forwarded-For", "198.51.100.34")
		req.Header.Set("User-Agent", "probe-user-agent")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s got HTTP %d, want %d", method, w.Code, status)
		}
		id := w.Header().Get(requestIDHeader)
		if len(w.Header().Values(requestIDHeader)) != 1 || !requestIDPattern.MatchString(id) || seen[id] {
			t.Fatalf("missing or reused server ID: %q", id)
		}
		seen[id] = true
		return w
	}

	for range 30 {
		w := request(http.MethodPost, "/api/v1/pay/info?order=probe-poll-query", http.StatusOK)
		if w.Body.String() != `{"status":"waiting"}` {
			t.Fatalf("changed healthy response: %s", w.Body)
		}
	}
	request(http.MethodGet, "/api/merchant/v1/order?external_order_id=probe-external-order", http.StatusUnauthorized)
	request(http.MethodGet, "/probe-unmatched?tag=probe-404-query", http.StatusNotFound)
	if records.Len() != 0 {
		t.Fatal("polling, unauthorized and unmatched requests must not emit routine logs")
	}

	w := request(http.MethodGet, "/pay/checkout/probe-unique-trade?src=probe-query-value", http.StatusServiceUnavailable)
	if w.Body.String() != `{"code":"service_unavailable"}` {
		t.Fatalf("changed failure response: %s", w.Body)
	}
	var entry map[string]any
	if err := json.Unmarshal(records.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}
	expected := map[string]any{
		"level": "WARN", "msg": "http_request_failed", "component": "simple_m0_http",
		"request_id": w.Header().Get(requestIDHeader), "build_sha": build,
		"method": "GET", "route": "buyer_checkout", "route_template": "/pay/checkout/:trade_id",
		"outcome": "unavailable", "status": float64(http.StatusServiceUnavailable),
	}
	for k, v := range expected {
		if entry[k] != v {
			t.Errorf("%s = %v, want %v", k, entry[k], v)
		}
	}
	if delay, ok := entry["duration_ms"].(float64); !ok || delay < 0 || len(entry) != len(expected)+2 {
		t.Fatalf("unexpected log shape: %s", &records)
	}
	if when, ok := entry["time"].(string); !ok || when == "" {
		t.Fatal("log timestamp missing")
	}
	for _, forbidden := range []string{"probe-", "203.0.113.49", "198.51.100.34"} {
		if strings.Contains(records.String(), forbidden) {
			t.Fatal("caller data leaked into structured log")
		}
	}
}

func TestRequestDiagnosticsFollowsStockIngress(t *testing.T) {
	router := gin.New()
	router.Use(admitIngress([]netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}), observeHTTPRequests("", func(httpRequestFailure) {
		t.Fatal("expected auth/ingress rejection or healthy probe is not a server failure")
	}))
	router.GET("/api/auth/info", func(c *gin.Context) { c.Status(http.StatusForbidden) })
	router.GET("/readyz", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	for _, tc := range []struct {
		path, remote string
		status       int
		wantID       bool
	}{
		{"/api/auth/info", "198.51.100.12:80", http.StatusNotFound, false},
		{"/api/auth/info", "192.0.2.12:80", http.StatusForbidden, true},
		{"/readyz", "198.51.100.12:80", http.StatusNoContent, true},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("X-Forwarded-Proto", "https")
		req.RemoteAddr = tc.remote
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != tc.status || requestIDPattern.MatchString(w.Header().Get(requestIDHeader)) != tc.wantID {
			t.Fatalf("ingress/auth behavior changed: HTTP %d, ID %t", w.Code, w.Header().Get(requestIDHeader) != "")
		}
	}
}

func TestRequestDiagnosticsCancellationAndUnknownLabels(t *testing.T) {
	var events []httpRequestFailure
	router := gin.New()
	router.Use(observeHTTPRequests("probe-tainted-build", func(event httpRequestFailure) {
		events = append(events, event)
	}))
	router.GET("/probe-private-static-template", func(c *gin.Context) {
		c.Status(http.StatusBadGateway)
	})
	router.GET("/normal-inner-deadline", func(c *gin.Context) {
		child, cancel := context.WithCancel(c.Request.Context())
		defer cancel()
		c.Request = c.Request.WithContext(child)
		c.Status(http.StatusOK)
	})
	router.GET("/cancelled", func(c *gin.Context) {})
	router.Handle("PROBETAINTED", "/unrecognized-method", func(c *gin.Context) {
		c.Status(http.StatusInternalServerError)
	})

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/normal-inner-deadline", nil))
	if len(events) != 0 || w.Code != http.StatusOK {
		t.Fatal("handler's own cancelled context is not a client cancellation")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/cancelled", nil).WithContext(ctx))
	if len(events) != 1 || events[0].outcome != "cancelled_before_response" || events[0].status != 0 {
		t.Fatalf("bad client cancellation classification: %+v", events)
	}

	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/probe-private-static-template", nil))
	if len(events) != 2 || events[1].build != "unknown" || events[1].route != "other" || events[1].template != "" ||
		events[1].outcome != "server_error" || events[1].status != http.StatusBadGateway {
		t.Fatalf("unlisted route or build escaped allowlist: %+v", events)
	}
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("PROBETAINTED", "/unrecognized-method", nil))
	if len(events) != 3 || events[2].method != "OTHER" {
		t.Fatalf("unlisted HTTP method escaped allowlist: %+v", events)
	}
}

func TestRequestDiagnosticsPreservesConnectionAbortWithoutNetHTTPPanicLog(t *testing.T) {
	events := make(chan httpRequestFailure, 4)
	router := gin.New()
	router.Use(observeHTTPRequests("", func(event httpRequestFailure) { events <- event }))
	router.GET("/pay/checkout/:trade_id", func(c *gin.Context) {
		panic("probe-sensitive-panic-value")
	})
	router.GET("/already-aborted", func(c *gin.Context) { panic(http.ErrAbortHandler) })

	var serverLog bytes.Buffer
	server := httptest.NewUnstartedServer(router)
	server.Config.ErrorLog = log.New(&serverLog, "", 0)
	server.Start()
	defer server.Close()

	for _, tc := range []struct{ path, outcome string }{
		{"/pay/checkout/probe-trade", "panic"}, {"/already-aborted", "aborted"},
	} {
		response, err := server.Client().Get(server.URL + tc.path)
		if response != nil {
			response.Body.Close()
		}
		if err == nil || response != nil {
			t.Fatalf("expected stock transport abort, response=%t error=%v", response != nil, err)
		}
		select {
		case logged := <-events:
			if logged.outcome != tc.outcome || logged.status != 0 || !requestIDPattern.MatchString(logged.id) {
				t.Fatalf("unexpected safe abort record: %+v", logged)
			}
		case <-time.After(time.Second):
			t.Fatal("abort record missing")
		}
	}
	server.Close()
	if serverLog.Len() != 0 {
		t.Fatal("raw panic or remote information reached the standard net/http logger")
	}
}

func TestRequestDiagnosticsFailureSinkHasBoundedAdmission(t *testing.T) {
	s := &httpFailureSink{started: time.Now(), pending: make(chan httpRequestFailure, 1)}
	s.once.Do(func() {}) // Simulate a stalled stderr consumer.
	s.submit(httpRequestFailure{id: "first"})
	s.next.Store(int64(time.Hour))
	s.submit(httpRequestFailure{id: "sampled"})
	select {
	case item := <-s.pending:
		if item.id != "first" {
			t.Fatal("unexpected diagnostic was admitted")
		}
	default:
		t.Fatal("empty sink after an eligible failure")
	}
	if len(s.pending) != 0 {
		t.Fatal("sampled failure reached the sink")
	}

	s.next.Store(0)
	s.submit(httpRequestFailure{id: "keep"})
	s.next.Store(0)
	done := make(chan struct{})
	go func() {
		s.submit(httpRequestFailure{id: "drop"})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		select {
		case <-s.pending:
		default:
		}
		t.Fatal("request blocked on a saturated diagnostic sink")
	}
	select {
	case kept := <-s.pending:
		if kept.id != "keep" {
			t.Fatal("saturated sink replaced an admitted record")
		}
	default:
		t.Fatal("saturated sink lost the admitted record")
	}
}

type readinessFixtureConnector struct {
	connectErr, pingErr     error
	connects, pings, closes int
	panicOnPing             bool
}

func (f *readinessFixtureConnector) Connect(context.Context) (driver.Conn, error) {
	f.connects++
	if f.connectErr != nil {
		return nil, f.connectErr
	}
	return readinessFixtureConn{f}, nil
}

func (*readinessFixtureConnector) Driver() driver.Driver { return nil }

type readinessFixtureConn struct{ f *readinessFixtureConnector }

func (readinessFixtureConn) Prepare(string) (driver.Stmt, error) {
	panic("readiness must not issue SQL through Prepare")
}

func (readinessFixtureConn) Begin() (driver.Tx, error) {
	panic("readiness must not begin a transaction")
}

func (c readinessFixtureConn) Close() error {
	c.f.closes++
	return nil
}

func (c readinessFixtureConn) Ping(ctx context.Context) error {
	c.f.pings++
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 2*time.Second {
		panic("readiness did not pass its original bounded context")
	}
	if c.f.panicOnPing {
		panic("private readiness panic")
	}
	return c.f.pingErr
}

func TestReadyzPrivateProbeClassOneSample(t *testing.T) {
	const private = "private-credential-host-detail"
	pg := func(code string) error {
		return fmt.Errorf("%s: %w", private, &pgconn.PgError{Code: code, Message: private})
	}
	for _, tc := range []struct {
		name, want          string
		connectErr, pingErr error
	}{
		{name: "healthy"},
		{name: "auth", want: "acquire_auth", connectErr: pg("28P01")},
		{name: "postgres", want: "acquire_postgres", connectErr: pg("57P03")},
		{name: "network", want: "acquire_network", connectErr: &net.OpError{Op: "dial", Err: errors.New(private)}},
		{name: "opaque ping", want: "ping_unknown", pingErr: driver.ErrBadConn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &readinessFixtureConnector{connectErr: tc.connectErr, pingErr: tc.pingErr}
			db := sql.OpenDB(f)
			defer db.Close()
			var records bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&records, nil))
			var events int
			router := gin.New()
			router.Use(observeHTTPRequests("", func(event httpRequestFailure) {
				events++
				if db.Stats().InUse != 0 {
					t.Fatal("readiness retained the connection after reporting")
				}
				writeHTTPFailure(logger, event)
			}))
			router.GET("/readyz", readyzHTTP(db))
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
			wantPings := 1
			if tc.connectErr != nil {
				wantPings = 0
			}
			if f.connects != 1 || f.pings != wantPings || response.Body.Len() != 0 || db.Stats().InUse != 0 ||
				!requestIDPattern.MatchString(response.Header().Get(requestIDHeader)) {
				t.Fatal("changed the stock readiness protocol or status-only response")
			}
			if tc.want == "" {
				if response.Code != http.StatusOK || events != 0 {
					t.Fatal("healthy probe changed HTTP status or logged a success")
				}
				return
			}
			var row map[string]any
			if response.Code != http.StatusServiceUnavailable || events != 1 ||
				json.Unmarshal(records.Bytes(), &row) != nil || row["db_probe"] != tc.want ||
				row["route_template"] != "/readyz" || row["outcome"] != "unavailable" ||
				strings.Contains(records.String(), private) || strings.Contains(records.String(), "28P01") ||
				strings.Contains(records.String(), "57P03") {
				t.Fatal("missing sanitized readiness failure or leaked raw error")
			}
			if tc.pingErr == driver.ErrBadConn && f.closes != 1 {
				t.Fatal("opaque failed connection was not discarded")
			}
		})
	}
}

func TestReadyzProbeAcquisitionWaitAndUnrelatedRoute(t *testing.T) {
	f := &readinessFixtureConnector{}
	db := sql.OpenDB(f)
	defer db.Close()
	db.SetMaxOpenConns(1)
	hold, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal("fixture connection unavailable")
	}
	defer hold.Close()
	var events []httpRequestFailure
	router := gin.New()
	router.Use(observeHTTPRequests("", func(event httpRequestFailure) {
		events = append(events, event)
	}))
	router.GET("/readyz", readyzHTTP(db))
	router.GET("/runtime", func(c *gin.Context) {
		c.Set(readyDBFailureKey, readyDBFailure{"acquire", "timeout"})
		c.Status(http.StatusServiceUnavailable)
	})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if w.Code != http.StatusServiceUnavailable || w.Body.Len() != 0 || f.connects != 1 || f.pings != 0 ||
		len(events) != 1 || events[0].dbProbe.label() != "acquire_timeout" {
		t.Fatal("the existing health deadline did not bound the checkout")
	}
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/runtime", nil))
	if len(events) != 2 || events[1].dbProbe.label() != "" {
		t.Fatal("readiness diagnostic was attached to a different route")
	}
}

func TestReadyzProbeDriverPanicDiscardsAndAborts(t *testing.T) {
	f := &readinessFixtureConnector{panicOnPing: true}
	db := sql.OpenDB(f)
	defer db.Close()
	var events []httpRequestFailure
	router := gin.New()
	router.Use(observeHTTPRequests("", func(event httpRequestFailure) {
		events = append(events, event)
	}))
	router.GET("/readyz", readyzHTTP(db))
	got := func() (panicValue any) {
		defer func() { panicValue = recover() }()
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return nil
	}()
	if got != http.ErrAbortHandler || f.pings != 1 || f.closes != 1 || db.Stats().InUse != 0 ||
		len(events) != 1 || events[0].outcome != "panic" || events[0].dbProbe.label() != "" {
		t.Fatal("panic changed HTTP abort or left the driver connection held")
	}
}
