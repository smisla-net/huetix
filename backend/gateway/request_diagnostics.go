package gateway

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/database"
)

const requestIDHeader = "X-Request-ID"
const readyDBFailureKey = "simple_m0_ready_db_failure"

type readyDBFailure struct{ phase, kind string }

func (f readyDBFailure) label() string {
	if f.phase != "acquire" && f.phase != "ping" {
		return ""
	}
	switch f.kind {
	case "timeout", "cancelled", "auth", "postgres", "network", "unknown":
		return f.phase + "_" + f.kind
	default:
		return ""
	}
}

func readyDBFailureKind(err error) string {
	return database.ProbeErrorKind(err)
}

func probeReadyDB(ctx context.Context, db *sql.DB) readyDBFailure {
	// DB.Conn uses the same acquisition/retry as DB.PingContext. Acquisition
	// includes connection setup as well as a possible pool wait.
	conn, err := db.Conn(ctx)
	if err != nil {
		return readyDBFailure{"acquire", readyDBFailureKind(err)}
	}
	defer conn.Close()
	// Use the same driver.Pinger as database/sql. Raw scopes the driver
	// lock and discards the connection even if the Pinger panics.
	err = conn.Raw(func(raw any) error {
		if p, ok := raw.(driver.Pinger); ok {
			return p.Ping(ctx)
		}
		return nil
	})
	if err != nil {
		return readyDBFailure{"ping", readyDBFailureKind(err)}
	}
	return readyDBFailure{}
}

type httpRequestFailure struct {
	id, build, method, route, template, outcome string
	status                                      int
	elapsed                                     time.Duration
	dbProbe                                     readyDBFailure
}

// Diagnostic-only routers have no owner journal.
func startRequestDiagnostics(build string) gin.HandlerFunc {
	return startObservedRequestDiagnostics(build, nil)
}

// The process sink is independent of a particular router or database.
func startObservedRequestDiagnostics(build string, observe func(string, int, time.Duration)) gin.HandlerFunc {
	return observeHTTPRequests(build, func(event httpRequestFailure) {
		httpFailureLog.submit(event)
		if observe != nil {
			observe(event.id, event.status, event.elapsed)
		}
	})
}

func observeHTTPRequests(build string, emit func(httpRequestFailure)) gin.HandlerFunc {
	build = diagnosticBuild(build)
	return func(c *gin.Context) {
		var nonce [16]byte
		// Go's crypto/rand.Read fills the buffer from the OS CSPRNG; caller
		// headers, session data and request paths never participate.
		_, _ = rand.Read(nonce[:])
		id := hex.EncodeToString(nonce[:])
		c.Header(requestIDHeader, id)

		start := time.Now()
		// Some handlers add an inner deadline to c.Request and cancel it
		// on normal return. Observe the original HTTP context, not that one.
		ctx := c.Request.Context()
		defer func() {
			status := c.Writer.Status()
			var outcome string
			if recovered := recover(); recovered != nil {
				outcome = "panic"
				if recovered == http.ErrAbortHandler {
					outcome = "aborted"
				}
				if !c.Writer.Written() {
					status = 0 // No HTTP status was sent.
				}
				emit(newHTTPFailure(c, id, build, outcome, status, start))
				// Preserve stock net/http connection-abort semantics, including
				// unknown Create outcomes. Do not pass a raw panic value, stack
				// or remote address to net/http's default panic logger.
				panic(http.ErrAbortHandler)
			}
			switch {
			case ctx.Err() != nil && !c.Writer.Written():
				outcome, status = "cancelled_before_response", 0
			case status == http.StatusServiceUnavailable:
				outcome = "unavailable"
			case status >= 500 && status <= 599:
				outcome = "server_error"
			default:
				// Ordinary polls/successes and expected client errors are quiet.
				return
			}
			emit(newHTTPFailure(c, id, build, outcome, status, start))
		}()
		c.Next()
	}
}

func newHTTPFailure(c *gin.Context, id, build, outcome string, status int, start time.Time) httpRequestFailure {
	route, template := diagnosticRoute(c.FullPath())
	var dbProbe readyDBFailure
	if template == "/readyz" && outcome == "unavailable" && status == http.StatusServiceUnavailable {
		value, _ := c.Get(readyDBFailureKey)
		dbProbe, _ = value.(readyDBFailure)
	}
	return httpRequestFailure{
		id: id, build: build, method: diagnosticMethod(c.Request.Method),
		route: route, template: template, outcome: outcome, status: status,
		elapsed: time.Since(start), dbProbe: dbProbe,
	}
}

func diagnosticMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return method
	default:
		return "OTHER"
	}
}

func diagnosticBuild(build string) string {
	if len(build) != 40 {
		return "unknown"
	}
	for _, r := range build {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return "unknown"
		}
	}
	return build
}

// Use only Gin's registered template, never URL.Path or RequestURI.
// Known templates are explicitly allowlisted; newly mounted or unmatched
// routes cannot add arbitrary text to log records.
func diagnosticRoute(template string) (route, safeTemplate string) {
	switch template {
	case "/api/merchant/v1/order", "/api/merchant/v2/order":
		return "merchant_order", template
	case "/pay/checkout/:trade_id", "/api/v1/pay/info":
		return "buyer_checkout", template
	case "/api/auth/login", "/api/auth/info", "/api/auth/logout", "/api/auth/workspace", "/login":
		return "owner_auth", template
	case "/api/admin/projects/:project_id/orders",
		"/api/admin/projects/:project_id/orders/:trade_id",
		"/api/admin/projects/:project_id/orders/:trade_id/diagnostics",
		"/api/admin/projects/:project_id/order-evidence",
		"/api/admin/projects/:project_id/payments",
		"/api/admin/projects/:project_id/payments/v2",
		"/api/admin/projects/:project_id/report",
		"/api/admin/projects/:project_id/checkout-analytics":
		return "owner_project", template
	case "/livez", "/readyz", "/runtime":
		return "health", template
	case "":
		return "unmatched", ""
	default:
		if strings.HasPrefix(template, "/api/admin/projects") {
			return "owner_project", ""
		}
		return "other", ""
	}
}

type httpFailureSink struct {
	once    sync.Once
	started time.Time
	next    atomic.Int64
	pending chan httpRequestFailure
}

var httpFailureLog = httpFailureSink{
	started: time.Now(),
	pending: make(chan httpRequestFailure, 16),
}

// Keep failure logs sampled and bounded even during an outage. The single
// process-owned sink is lazy, does not block HTTP on stderr and never retains
// request objects. IDs on quiet/dropped requests will not appear in logs.
func (s *httpFailureSink) submit(failure httpRequestFailure) {
	now := int64(time.Since(s.started))
	next := s.next.Load()
	if now < next || !s.next.CompareAndSwap(next, now+int64(time.Second)) {
		return
	}
	s.once.Do(func() {
		go func() {
			log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
			for item := range s.pending {
				writeHTTPFailure(log, item)
			}
		}()
	})
	select {
	case s.pending <- failure:
	default:
	}
}

func writeHTTPFailure(log *slog.Logger, failure httpRequestFailure) {
	fields := []any{
		"component", "simple_m0_http",
		"request_id", failure.id,
		"build_sha", failure.build,
		"method", failure.method,
		"route", failure.route,
		"route_template", failure.template,
		"outcome", failure.outcome,
		"status", failure.status,
		"duration_ms", failure.elapsed.Milliseconds(),
	}
	if f := failure.dbProbe.label(); f != "" &&
		failure.template == "/readyz" && failure.outcome == "unavailable" && failure.status == http.StatusServiceUnavailable {
		fields = append(fields, "db_probe", f)
	}
	log.Warn("http_request_failed", fields...)
}
