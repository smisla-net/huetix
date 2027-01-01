package gateway_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const tonExactTLSMarker = "huetix-test:ton-owner-exact-trade-v16"

// The carrier programs only its ordinary disposable TON peer pair. Fail
// before migration if the runtime or fixture shape is different.
func requireTONExactTLSMarkedPeers(t *testing.T, ctx context.Context, migrator, runtime *sql.DB) {
	t.Helper()
	ifaces, err := net.Interfaces()
	if err != nil || len(ifaces) != 1 || ifaces[0].Name != "lo" || ifaces[0].Flags&net.FlagLoopback == 0 {
		t.Fatal("TON_EXACT_TLS_LOOPBACK_ONLY")
	}
	for _, peer := range []struct {
		db   *sql.DB
		role string
	}{{migrator, "diag_ton_migrate"}, {runtime, "diag_ton_runtime"}} {
		var allowed bool
		if peer.db.QueryRowContext(ctx, `SELECT current_user=$1 AND current_user=session_user
		  AND current_setting('server_version_num') IN ('180006','180007') AND current_setting('listen_addresses')=''
		  AND inet_server_addr() IS NULL AND inet_client_addr() IS NULL AND NOT pg_is_in_recovery()
		  AND to_regnamespace('huetix_m0') IS NULL AND EXISTS (
		    SELECT FROM pg_database WHERE datname=current_database() AND datname=$2
		    AND shobj_description(oid,'pg_database')=$3 AND pg_get_userbyid(datdba)='diag_ton_migrate')`,
			peer.role, tonReviewFixtureDatabase, tonExactTLSMarker).Scan(&allowed) != nil || !allowed {
			t.Fatal("TON_EXACT_TLS_MARKED_PEER_SCOPE")
		}
	}
}

func tonExactTLSClient(t *testing.T, h http.Handler, host string) *http.Client {
	t.Helper()
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("TON_EXACT_TLS_SYNTHETIC_KEY")
	}
	now := time.Now()
	profile := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{host},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(10 * time.Minute),
		BasicConstraintsValid: true, IsCA: true,
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, profile, profile, pub, private)
	if err != nil {
		t.Fatal("TON_EXACT_TLS_SYNTHETIC_CERT")
	}
	pinned, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal("TON_EXACT_TLS_PARSE_CERT")
	}
	roots := x509.NewCertPool()
	roots.AddCert(pinned)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.TLS.ServerName != host || r.Host != host {
			http.Error(w, "fixture TLS authority", http.StatusMisdirectedRequest)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	addr, ok := srv.Listener.Addr().(*net.TCPAddr)
	if !ok || !addr.IP.IsLoopback() {
		t.Fatal("TON_EXACT_TLS_LISTEN_SCOPE")
	}
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12,
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: private}}}
	srv.StartTLS()

	transport := &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: roots, ServerName: host, MinVersion: tls.VersionTLS12},
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if network != "tcp" || address != net.JoinHostPort(host, "443") {
				return nil, &net.AddrError{Err: "fixture destination refused"}
			}
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", addr.String())
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 4 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func proveTONExactTradeOwnerHTTPS(t *testing.T, ctx context.Context, db *sql.DB, h http.Handler,
	origin, username, password, projectA, projectB, projectC, olderTrade, expected, observed, txHash string, at time.Time) {
	t.Helper()
	snapshot := func() string {
		// Only the already seeded disposable ledger is read. Compare the
		// canonical state across the actual network requests, not row counts alone.
		var digest string
		if db.QueryRowContext(ctx, `SELECT md5(jsonb_build_array(
		  (SELECT jsonb_agg(to_jsonb(p) ORDER BY id) FROM huetix_m0.projects p),
		  (SELECT jsonb_agg(to_jsonb(o) ORDER BY trade_id) FROM huetix_m0.orders o),
		  (SELECT jsonb_agg(to_jsonb(i) ORDER BY network,account_raw,tx_hash) FROM huetix_m0.ton_inbox i),
		  (SELECT jsonb_agg(to_jsonb(d) ORDER BY network,account_raw,tx_hash) FROM huetix_m0.ton_dispositions d),
		  (SELECT jsonb_agg(to_jsonb(w) ORDER BY network,account_raw) FROM huetix_m0.ton_watch w),
		  (SELECT count(*) FROM huetix_m0.payment_effects),
		  (SELECT count(*) FROM huetix_m0.callback_outbox),
		  (SELECT count(*) FROM huetix_m0.callback_delivery)
		)::text)`).Scan(&digest) != nil || len(digest) != 32 {
			t.Fatal("TON_EXACT_TLS_SNAPSHOT")
		}
		return digest
	}
	before := snapshot()
	host := strings.TrimPrefix(origin, "https://")
	if host != "review-owner.example.org" || origin != "https://"+host {
		t.Fatal("TON_EXACT_TLS_CANONICAL_ORIGIN")
	}
	client := tonExactTLSClient(t, h, host)
	var cookie *http.Cookie
	var csrf string
	request := func(method, path string, payload []byte, authenticated bool, expectedStatus int) ([]byte, http.Header) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, origin+path, bytes.NewReader(payload))
		if err != nil {
			t.Fatal("TON_EXACT_TLS_REQUEST")
		}
		req.Header.Set("Origin", origin)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if authenticated {
			req.AddCookie(cookie)
			req.Header.Set("X-Huetix-CSRF", csrf)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal("TON_EXACT_TLS_EXCHANGE")
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024+1))
		if err != nil || len(raw) > 16*1024 ||
			resp.TLS == nil || len(resp.TLS.VerifiedChains) != 1 ||
			resp.StatusCode != expectedStatus || resp.Header.Get("Cache-Control") != "no-store" ||
			resp.Header.Get("Content-Type") != "application/json; charset=utf-8" {
			t.Fatal("TON_EXACT_TLS_EXACT_RESPONSE")
		}
		return raw, resp.Header
	}

	path := func(p string) string { return "/api/admin/projects/" + p + "/payment-review" }
	exact := func(p, id string) string { return path(p) + "?trade_id=" + id }
	expectError := func(raw []byte, status int, code string) {
		t.Helper()
		var body struct {
			Code  int `json:"code"`
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		strict := json.NewDecoder(bytes.NewReader(raw))
		strict.DisallowUnknownFields()
		if strict.Decode(&body) != nil || strict.Decode(new(any)) != io.EOF ||
			body.Code != status || body.Error.Code != code {
			t.Fatal("TON_EXACT_TLS_SCOPE_ERROR")
		}
	}
	raw, _ := request(http.MethodGet, exact(projectA, olderTrade), nil, false, 403)
	expectError(raw, 403, "auth.session_expired")
	passwordJSON, err := json.Marshal(map[string]string{"username": username, "password": password})
	if err != nil {
		t.Fatal("TON_EXACT_TLS_LOGIN_BODY")
	}
	raw, headers := request(http.MethodPost, "/api/auth/login", passwordJSON, false, 200)
	var login struct {
		Code int `json:"code"`
		Data struct {
			State string `json:"state"`
			CSRF  string `json:"csrf_token"`
		} `json:"data"`
	}
	cookies := (&http.Response{Header: headers}).Cookies()
	if json.Unmarshal(raw, &login) != nil || login.Code != 200 || login.Data.State != "authenticated" || len(login.Data.CSRF) != 64 ||
		len(cookies) != 1 || cookies[0].Name != "__Host-huetix-owner-v1" || !cookies[0].Secure || !cookies[0].HttpOnly {
		t.Fatal("TON_EXACT_TLS_ORDINARY_OWNER_LOGIN")
	}
	cookie, csrf = cookies[0], login.Data.CSRF

	type item struct {
		Trade    string `json:"trade_id"`
		Method   string `json:"method"`
		Outcome  string `json:"disposition"`
		Hash     string `json:"tx_hash"`
		Expected string `json:"expected_raw"`
		Observed string `json:"observed_raw"`
		Decimals int    `json:"asset_decimals"`
		At       string `json:"received_at"`
	}
	results := func(raw []byte) []item {
		t.Helper()
		var out struct {
			Code int `json:"code"`
			Data struct {
				Coverage string `json:"coverage"`
				Limit    int    `json:"limit"`
				HasMore  bool   `json:"has_more"`
				Items    []item `json:"items"`
			} `json:"data"`
		}
		strict := json.NewDecoder(bytes.NewReader(raw))
		strict.DisallowUnknownFields()
		if strict.Decode(&out) != nil || strict.Decode(new(any)) != io.EOF || out.Code != 200 ||
			out.Data.Coverage != "saved_order_linked_ton_review" || out.Data.Limit != 50 || out.Data.HasMore || out.Data.Items == nil {
			t.Fatal("TON_EXACT_TLS_REVIEW_WIRE")
		}
		return out.Data.Items
	}
	raw, _ = request(http.MethodGet, exact(projectA, olderTrade), nil, true, 200)
	old := results(raw)
	if len(old) != 1 || old[0] != (item{olderTrade, "usdt.ton", "overpayment", txHash, expected, observed, 6, at.Format(time.RFC3339)}) {
		t.Fatal("TON_EXACT_TLS_OLDER_EVIDENCE")
	}
	raw, _ = request(http.MethodGet, path(projectB), nil, true, 200)
	b := results(raw)
	if len(b) != 1 || b[0].Trade != "b-gram" || b[0].Method != "ton.gram" || b[0].Outcome != "late" {
		t.Fatal("TON_EXACT_TLS_B_POSITIVE_CONTROL")
	}
	foreign, _ := request(http.MethodGet, exact(projectB, olderTrade), nil, true, 200)
	absent, _ := request(http.MethodGet, exact(projectA, "TONPAYMENTOTHER999"), nil, true, 200)
	if len(results(foreign)) != 0 || len(results(absent)) != 0 || !bytes.Equal(foreign, absent) {
		t.Fatal("TON_EXACT_TLS_CROSS_PROJECT_DISCLOSURE")
	}
	raw, _ = request(http.MethodGet, exact(projectC, olderTrade), nil, true, 404)
	expectError(raw, 404, "project_not_found")
	raw, _ = request(http.MethodGet, exact(projectA, olderTrade)+"&trade_id="+olderTrade, nil, true, 400)
	expectError(raw, 400, "invalid_request")
	request(http.MethodPost, "/api/auth/logout", nil, true, 200)
	raw, _ = request(http.MethodGet, exact(projectA, olderTrade), nil, true, 403)
	expectError(raw, 403, "auth.session_expired")

	var zero bool
	if db.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT FROM huetix_m0.payment_effects)
	  AND NOT EXISTS(SELECT FROM huetix_m0.callback_outbox)
	  AND NOT EXISTS(SELECT FROM huetix_m0.callback_delivery)
	  AND NOT EXISTS(SELECT FROM huetix_m0.orders WHERE status<>'waiting')`).Scan(&zero) != nil ||
		!zero || snapshot() != before {
		t.Fatal("TON_EXACT_TLS_READ_MUTATED_LEDGER")
	}
	t.Log("PASS TON_OWNER_EXACT_TRADE_V16_HTTPS_PG_READ_ONLY")
}
