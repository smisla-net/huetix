package merchant

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	fixtureTrade       = "AbCdEfGhIjKlMnOpQr"
	fixtureURIEnv      = "HUETIX_SDK_GO_FIXTURE_ORIGIN"
	fixtureChildEnv    = "HUETIX_SDK_GO_FIXTURE_CHILD"
	fixtureRequestID   = "0123456789abcdef0123456789abcdef"
	fixtureHidden      = "untrusted-private-response"
	fixtureTONMemo     = "48391726"
	fixtureTONAddress  = "UQAREREREREREREREREREREREREREREREREREREREREREbvW"
	fixtureTONRaw      = "0:1111111111111111111111111111111111111111111111111111111111111111"
	fixtureTONMaster   = "EQCxE6mUtQJKFnGfaROTKOt1lZbDiiX1kCixRv7Nw2Id_sDs"
	fixtureTONContract = "ton-memo-v1"
)

var (
	fixtureA             = fixtureBearer(11)
	fixtureB             = fixtureBearer(22)
	fixtureRead          = fixtureBearer(33)
	fixtureBadTONAddress = map[string]string{
		"ton-invalid-crc": "UQAREREREREREREREREREREREREREREREREREREREREREbvX",
		"ton-bounceable":  "EQAREREREREREREREREREREREREREREREREREREREREREeYT",
		"ton-testnet":     "0QAREREREREREREREREREREREREREREREREREREREREREQBc",
		"ton-masterchain": "Uf8REREREREREREREREREREREREREREREREREREREREREUSe",
	}
)

func fixtureBearer(n byte) string {
	b := make([]byte, 32)
	for i := range b {
		b[i] = n
	}
	return "hxp1_" + base64.RawURLEncoding.EncodeToString(b)
}

func TestSDKInputsAndStrictWire(t *testing.T) {
	for _, badOrigin := range []string{"http://merchant.example", "https://auth@merchant.example", "https://merchant.example/path",
		"https://merchant.example?query=x", "https://merchant.example:0", "https://merchant.example\n"} {
		if _, err := NewClient(badOrigin, fixtureA); err == nil {
			t.Fatal("invalid origin accepted")
		}
	}
	if _, err := NewClient("https://checkout.example.org", fixtureA[:len(fixtureA)-1]+"B"); err == nil {
		t.Fatal("noncanonical bearer accepted")
	}
	origin, authority, err := parseOrigin("https://CHECKOUT.example.org:443/")
	if err != nil || origin != "https://checkout.example.org:443" || authority != "checkout.example.org:443" {
		t.Fatal("explicit authority was discarded")
	}
	c, err := NewClient(origin, fixtureA)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"0.00", "01.0", "1e2", "12.300", "12.30\n"} {
		if _, err := c.CreateOrder(context.Background(), CreateOrderInput{ExternalOrderID: "before_io", Money: bad}); err == nil {
			t.Fatal("invalid amount admitted")
		}
	}
	for _, bad := range []string{" invalid", "x\x85", "invalid\xff", strings.Repeat("x", 129)} {
		if _, err := c.GetOrder(context.Background(), bad); err == nil {
			t.Fatal("invalid reference admitted")
		}
	}
	for _, form := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		if strings.Contains(fmt.Sprintf(form, c), fixtureA) || strings.Contains(fmt.Sprintf(form, *c), fixtureA) {
			t.Fatal("formatted client exposes credential")
		}
	}
	if strictPacket([]byte("{\"a\":\"\\ud800\"}")) != nil ||
		strictPacket([]byte("{\"a\":1,\"\\u0061\":2}")) != nil ||
		strictPacket([]byte("{\"a\":\"\\ud83d\\ude80\",\"b\":[1.5,null]}")) == nil {
		t.Fatal("wrong strict JSON/Unicode admission")
	}
}

func fixtureReply(w http.ResponseWriter, status int, data map[string]any, code string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Request-ID", fixtureRequestID)
	w.WriteHeader(status)
	out := map[string]any{"code": status}
	if data != nil {
		out["data"] = data
	} else {
		out["error"] = map[string]any{"code": code}
	}
	_ = json.NewEncoder(w).Encode(out)
}

func TestCreateCancellationDistinguishesNoDispatchFromUnknown(t *testing.T) {
	for _, profile := range []string{"v1", "v2"} {
		for _, cancelBefore := range []bool{true, false} {
			name := profile + "/after_entering_transport"
			if cancelBefore {
				name = profile + "/already_canceled"
			}
			t.Run(name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if cancelBefore {
					cancel()
				}
				calls := 0
				tr := manualTestRoundTrip(func(req *http.Request) (*http.Response, error) {
					calls++
					cancel()
					return nil, req.Context().Err()
				})
				var err error
				if profile == "v1" {
					c, errNew := NewClient("https://checkout.invalid", fixtureA)
					if errNew != nil {
						t.Fatal(errNew)
					}
					c.http.Transport = tr
					_, err = c.CreateOrder(ctx, CreateOrderInput{ExternalOrderID: "same-reference", Money: "1.20"})
				} else {
					c, errNew := NewManualFiatClient("https://checkout.invalid", fixtureA)
					if errNew != nil {
						t.Fatal(errNew)
					}
					c.wire.http.Transport = tr
					_, err = c.CreateOrder(ctx, ManualFiatCreateInput{ExternalOrderID: "same-reference", Fiat: "JPY", Money: "100"})
				}
				wantCalls, wantUnknown := 1, true
				if cancelBefore {
					wantCalls, wantUnknown = 0, false
				}
				var sdkErr *Error
				if !errors.As(err, &sdkErr) || sdkErr.Kind != TransportError || sdkErr.Code != "transport_failed" ||
					sdkErr.HTTPStatus != 0 || sdkErr.RequestID != "" || sdkErr.OutcomeUnknown != wantUnknown || calls != wantCalls {
					t.Fatalf("unexpected cancellation outcome: %#v, transport calls: %d (want %d)", sdkErr, calls, wantCalls)
				}
			})
		}
	}
}

type cancelOnEOF struct {
	io.Reader
	cancel context.CancelFunc
}

func (r cancelOnEOF) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF {
		r.cancel()
	}
	return n, err
}

func TestCanceledBodyEOFDoesNotConfirmAnOutcome(t *testing.T) {
	for _, tc := range []struct {
		op     string
		status int
		body   string
	}{
		{"create", 409, `{"code":409,"error":{"code":"intent_conflict"}}`},
		{"read", 404, `{"code":404,"error":{"code":"order_not_found"}}`},
		{"confirm", 200, connectionProof},
	} {
		t.Run(tc.op, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c, err := NewClient("https://checkout.invalid", fixtureA)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			c.http.Transport = manualTestRoundTrip(func(req *http.Request) (*http.Response, error) {
				calls++
				h := make(http.Header)
				h.Set("X-Request-ID", fixtureRequestID)
				h.Set("Content-Type", "application/json")
				h.Set("Cache-Control", "no-store")
				body := cancelOnEOF{strings.NewReader(tc.body), cancel}
				return &http.Response{StatusCode: tc.status, Header: h, Request: req, ContentLength: -1,
					TransferEncoding: []string{"chunked"}, Body: io.NopCloser(body)}, nil
			})
			switch tc.op {
			case "create":
				_, err = c.CreateOrder(ctx, CreateOrderInput{ExternalOrderID: "same-reference", Money: "1.20"})
			case "read":
				_, err = c.GetOrder(ctx, "same-reference")
			case "confirm":
				err = c.ConfirmProject(ctx, "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
			}
			var e *Error
			if !errors.As(err, &e) || e.Kind != TransportError || e.Code != "transport_failed" ||
				e.HTTPStatus != 0 || e.RequestID != fixtureRequestID || e.OutcomeUnknown != (tc.op == "create") || calls != 1 {
				t.Fatalf("canceled response: %#v, transport calls: %d", e, calls)
			}
		})
	}
}

func TestConfirmProjectExactHTTPSGet(t *testing.T) {
	const origin = "https://checkout.example.org:443"
	const projectA = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const projectB = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const proof = `{"same_project":true}`
	for _, tc := range []struct {
		name, project, body, cache, location string
		status                               int
		kind                                 ErrorKind
		code                                 string
		calls                                int
	}{
		{name: "configured project", project: projectA, status: 200, body: proof, cache: "no-store", calls: 1},
		{name: "foreign project stays neutral", project: projectB, status: 404, kind: APIError, code: "project_not_confirmed", calls: 1},
		{name: "missing proof cache header", project: projectA, status: 200, body: proof,
			kind: ProtocolError, code: "invalid_connection_response", calls: 1},
		{name: "200 alone is not project proof", project: projectA, status: 200, body: `{"same_project":null}`, cache: "no-store",
			kind: ProtocolError, code: "invalid_connection_response", calls: 1},
		{name: "redirect refused without alternate request", project: projectA, status: 302,
			location: "https://redirect.example.invalid/api/merchant/v1/connection",
			kind:     ProtocolError, code: "unexpected_http_status", calls: 1},
		{name: "malformed project never dispatched", project: "prj_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewClient(origin, fixtureRead)
			if err != nil {
				t.Fatal(err)
			}
			requests := 0
			// Replace only the transport. Keep the real SDK request builder,
			// http.Client and redirect policy; no socket/DNS/real bearer.
			c.http.Transport = manualTestRoundTrip(func(req *http.Request) (*http.Response, error) {
				requests++
				wantProject := req.Header.Values("X-Huetix-Expected-Project")
				bearer := req.Header.Values("Authorization")
				if requests != 1 || req.Method != http.MethodGet ||
					req.URL.String() != origin+"/api/merchant/v1/connection" || req.Host != "checkout.example.org:443" ||
					len(wantProject) != 1 || wantProject[0] != tc.project ||
					len(bearer) != 1 || bearer[0] != "Bearer "+fixtureRead ||
					req.Header.Get("Accept") != "application/json" || req.Header.Get("Cookie") != "" ||
					req.Header.Get("Content-Type") != "" || req.Body != nil || req.GetBody != nil || req.ContentLength != 0 {
					t.Fatal("project check sent a wrong request or attempted redirect/fallback")
				}
				h := make(http.Header)
				h.Set("Content-Type", "application/json; charset=utf-8")
				h.Set("X-Request-ID", fixtureRequestID)
				if tc.cache != "" {
					h.Set("Cache-Control", tc.cache)
				}
				if tc.location != "" {
					h.Set("Location", tc.location)
				}
				return &http.Response{StatusCode: tc.status, Header: h, Request: req,
					ContentLength: int64(len(tc.body)), Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			err = c.ConfirmProject(context.Background(), tc.project)
			if requests != tc.calls {
				t.Fatalf("project verification sent %d requests; want %d", requests, tc.calls)
			}
			if tc.calls == 0 {
				if err == nil {
					t.Fatal("malformed project not refused")
				}
				return
			}
			if tc.kind == "" {
				if err != nil {
					t.Fatal("valid configured project proof not accepted", err)
				}
				return
			}
			var observed *Error
			if !errors.As(err, &observed) || observed.Kind != tc.kind || observed.Code != tc.code ||
				observed.HTTPStatus != tc.status || observed.RequestID != fixtureRequestID || observed.OutcomeUnknown {
				t.Fatal("incorrect read-only refusal for project verification", err)
			}
		})
	}
}

func TestMerchantTLSWire(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("isolated SSL_CERT_FILE fixture is qualified on Linux")
	}
	var redirections atomic.Int32
	trap := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirections.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer trap.Close()

	orders, seen := make(map[string]map[string]any), make(map[string]int)
	var mu sync.Mutex
	var origin string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		here := origin
		mu.Unlock()
		if r.URL.Path != orderPath || r.Host != strings.TrimPrefix(here, "https://") {
			fixtureReply(w, 404, nil, "order_not_found")
			return
		}
		var project string
		switch r.Header.Get("Authorization") {
		case "Bearer " + fixtureA, "Bearer " + fixtureRead:
			project = "A"
		case "Bearer " + fixtureB:
			project = "B"
		default:
			fixtureReply(w, 401, nil, "credential_authentication_failed")
			return
		}
		var payload createPost
		if r.Method == http.MethodPost {
			if r.Header.Get("Authorization") == "Bearer "+fixtureRead {
				fixtureReply(w, 401, nil, "credential_authentication_failed")
				return
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 2049)).Decode(&payload); err != nil || payload.Fiat != "USD" {
				fixtureReply(w, 400, nil, "invalid_request")
				return
			}
		}
		ref := payload.ExternalOrderID
		if r.Method == http.MethodGet {
			ref = r.URL.Query().Get("external_order_id")
		}
		key := project + ":" + ref
		mu.Lock()
		seen[key]++
		prior := orders[key]
		mu.Unlock()
		if r.Method == http.MethodGet {
			if ref == "short-read" {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Length", strconv.Itoa(len(fixtureHidden)+5))
				w.Header().Set("X-Request-ID", fixtureRequestID)
				w.WriteHeader(200)
				_, _ = io.WriteString(w, fixtureHidden)
				return
			}
			if prior == nil {
				fixtureReply(w, 404, nil, "order_not_found")
			} else {
				fixtureReply(w, 200, prior, "")
			}
			return
		}

		method := payload.Method
		if method == "ethereum.erc20" {
			method = "ethereum.eth"
		}
		newOrder := map[string]any{
			"external_order_id": ref, "trade_id": fixtureTrade, "trade_type": method,
			"fiat": "USD", "mode": "fixed", "money": payload.Money, "amount": "12.309999999999999999",
			"amount_raw": "12309999999999999999", "rate": "0.999999999999999999999", "rate_unit": "USD/USDT",
			"crypto": "USDT", "address": "0x" + strings.Repeat("a", 40), "token_contract": "0x" + strings.Repeat("b", 40),
			"status": 1, "expired_at": 1800000000, "chain_id": 56, "decimals": 18,
			"payment_url": here + "/pay/checkout/" + fixtureTrade,
		}
		if method == "ethereum.eth" {
			newOrder["crypto"], newOrder["rate_unit"], newOrder["chain_id"], newOrder["token_contract"] = "ETH", "USD/ETH", 1, nil
		}
		if method == "ton.gram" || method == "usdt.ton" {
			if (payload.PaymentContract == nil || *payload.PaymentContract != fixtureTONContract) && ref != "ton-accepts-bad-request" {
				fixtureReply(w, 400, nil, "memo_contract_required")
				return
			}
			crypto, decimals, amount, raw, jetton := "GRAM", 9, "12.3", "12300000000", ""
			var master any
			if method == "usdt.ton" {
				crypto, decimals, amount, raw, jetton = "USDT", 6, "12.3", "12300000", "jetton="+fixtureTONMaster+"&"
				master = fixtureTONMaster
			}
			newOrder["crypto"], newOrder["rate_unit"], newOrder["network"], newOrder["address"] = crypto, "USD/"+crypto, "ton-mainnet", fixtureTONAddress
			newOrder["network_global_id"], newOrder["chain_id"], newOrder["token_contract"], newOrder["decimals"] = -239, nil, master, decimals
			memo := fixtureTONMemo
			if method == "usdt.ton" {
				memo = "48273160"
			}
			newOrder["memo_required"], newOrder["memo"], newOrder["payment_contract"] = true, memo, fixtureTONContract
			newOrder["amount"], newOrder["amount_raw"], newOrder["rate"] = amount, raw, "1.00"
			newOrder["address_raw"], newOrder["amount_policy"], newOrder["matching_policy"] =
				fixtureTONRaw, "ton-invoice-exact-v1", "ton-invoice-memo-v1"
			newOrder["payment_uri"] = "ton://transfer/" + fixtureTONAddress + "?" + jetton + "amount=" + raw + "&text=" + memo
			switch ref {
			case "ton-no-required":
				delete(newOrder, "memo_required")
			case "ton-optional":
				newOrder["memo_required"] = false
			case "ton-no-memo":
				delete(newOrder, "memo")
			case "ton-bad-memo":
				badMemo := "HX-" + strings.Repeat("ab", 16)
				newOrder["memo"] = badMemo
				newOrder["payment_uri"] = strings.Replace(newOrder["payment_uri"].(string), "&text="+memo, "&text="+badMemo, 1)
			case "ton-bad-network":
				newOrder["network"] = "ton"
			case "ton-bad-global":
				newOrder["network_global_id"] = -3
			case "ton-bad-decimals":
				newOrder["decimals"] = 18
			case "ton-bad-contract":
				newOrder["payment_contract"] = "epusdt-ton-memo-v1"
			case "ton-bad-raw":
				newOrder["amount_raw"] = "1"
			case "ton-bad-link":
				newOrder["payment_uri"] = "ton://transfer/synthetic"
			case "ton-bad-master":
				newOrder["token_contract"] = nil
			case "ton-wrong-address-raw":
				newOrder["address_raw"] = "0:" + strings.Repeat("aa", 32)
			case "ton-missing-address-raw":
				delete(newOrder, "address_raw")
			case "ton-wrong-amount-policy":
				newOrder["amount_policy"] = "legacy-usd"
			case "ton-wrong-matching-policy":
				newOrder["matching_policy"] = "amount-only"
			case "ton-missing-matching-policy":
				delete(newOrder, "matching_policy")
			}
			if bad, ok := fixtureBadTONAddress[ref]; ok {
				newOrder["address"] = bad
				newOrder["payment_uri"] = "ton://transfer/" + bad + "?" + jetton + "amount=" + raw + "&text=" + memo
			}
		}
		switch ref {
		case "foreign-link":
			newOrder["payment_url"] = trap.URL + "/pay/checkout/" + fixtureTrade
			fixtureReply(w, 201, newOrder, "")
			return
		case "foreign-ref":
			newOrder["external_order_id"] = "another"
			fixtureReply(w, 201, newOrder, "")
			return
		case "missing-memo":
			newOrder["memo_required"] = true
			fixtureReply(w, 201, newOrder, "")
			return
		case "numeric-money":
			newOrder["money"] = 12.3
			fixtureReply(w, 201, newOrder, "")
			return
		case "duplicate-json", "unsafe-integer", "fraction-expires", "short", "short-no-id", "short-duplicate", "short-combined", "short-malformed":
			order, _ := json.Marshal(newOrder)
			packet := "{\"code\":201,\"data\":" + string(order) + "}"
			switch ref {
			case "duplicate-json":
				packet = strings.TrimSuffix(packet, "}") + ",\"\\u0064ata\":" + string(order) + "}"
			case "unsafe-integer":
				packet = strings.Replace(packet, "1800000000", "9007199254740993", 1)
			case "fraction-expires":
				packet = strings.Replace(packet, "1800000000", "1800000000.0", 1)
			default:
				w.Header().Set("Content-Length", strconv.Itoa(len(packet)+5))
				switch ref {
				case "short":
					w.Header().Set("X-Request-ID", fixtureRequestID)
				case "short-duplicate":
					w.Header().Add("X-Request-ID", fixtureRequestID)
					w.Header().Add("X-Request-ID", fixtureRequestID)
				case "short-combined":
					w.Header().Set("X-Request-ID", fixtureRequestID+", "+fixtureRequestID)
				case "short-malformed":
					w.Header().Set("X-Request-ID", fixtureA)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(201)
			_, _ = io.WriteString(w, packet)
			return
		case "redirect":
			w.Header().Set("Location", trap.URL+"/never")
			w.Header().Set("X-Request-ID", fixtureRequestID)
			w.WriteHeader(307)
			_, _ = io.WriteString(w, fixtureHidden)
			return
		case "not-ready":
			fixtureReply(w, 503, nil, "payment_not_ready")
			return
		case "unexpected-error", "duplicate-id":
			if ref == "duplicate-id" {
				w.Header().Add("X-Request-ID", fixtureRequestID)
				w.Header().Add("X-Request-ID", fixtureRequestID)
			} else {
				w.Header().Set("X-Request-ID", fixtureRequestID)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(503)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 503, "error": map[string]string{"code": fixtureHidden + fixtureA}})
			return
		case "unexpected-4xx":
			fixtureReply(w, 409, nil, fixtureHidden)
			return
		case "malformed-4xx":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(403)
			_, _ = io.WriteString(w, fixtureHidden)
			return
		case "large":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", "65537")
			w.WriteHeader(201)
			_, _ = io.WriteString(w, strings.Repeat("x", 65_537))
			return
		case "slow":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Request-ID", fixtureRequestID)
			w.WriteHeader(201)
			w.(http.Flusher).Flush()
			ticker := time.NewTicker(15 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-r.Context().Done():
					return
				case <-ticker.C:
					_, _ = io.WriteString(w, " ")
					w.(http.Flusher).Flush()
				}
			}
		}
		if prior != nil && (prior["money"] != payload.Money || prior["trade_type"] != method) {
			fixtureReply(w, 409, nil, "intent_conflict")
		} else if prior != nil {
			fixtureReply(w, 200, prior, "")
		} else {
			mu.Lock()
			orders[key] = newOrder
			mu.Unlock()
			if ref == "drop-ack" {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					_ = conn.Close()
				}
			} else {
				fixtureReply(w, 201, newOrder, "")
			}
		}
	}))
	mu.Lock()
	origin = srv.URL
	mu.Unlock()
	defer srv.Close()

	dir := t.TempDir()
	pemPath := filepath.Join(dir, "fixture.pem")
	if err := os.WriteFile(pemPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(mode, roots string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestMerchantTLSWireChild$", "-test.v", "-test.timeout=20s")
		// No ambient credentials, proxy configuration, or trust root.
		cmd.Env = []string{fixtureChildEnv + "=" + mode, fixtureURIEnv + "=" + origin,
			"SSL_CERT_FILE=" + roots, "SSL_CERT_DIR=" + dir, "HTTPS_PROXY=http://127.0.0.1:2"}
		if mode == "untrusted" {
			cmd.Env[3] = "SSL_CERT_DIR=" + t.TempDir()
		}
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fixture %s: %v\n%s", mode, err, output)
		}
		t.Logf("%s", output)
	}
	run("trusted", pemPath)
	run("untrusted", "/dev/null")
	mu.Lock()
	defer mu.Unlock()
	if redirections.Load() != 0 || seen["A:drop-ack"] != 3 || seen["A:no-trust"] != 0 {
		t.Fatal("unexpected redirect, transport retry, or untrusted TLS request")
	}
	for _, ref := range []string{"short", "short-no-id", "short-duplicate", "short-combined", "short-malformed", "short-read", "slow"} {
		if seen["A:"+ref] != 1 {
			t.Fatalf("late body fixture %s did not receive exactly one request", ref)
		}
	}
}

func TestMerchantTLSWireChild(t *testing.T) {
	mode, origin := os.Getenv(fixtureChildEnv), os.Getenv(fixtureURIEnv)
	if mode != "trusted" && mode != "untrusted" {
		t.Skip("internal TLS process")
	}
	ctx := context.Background()
	newClient := func(token string, opts ...ClientOptions) *Client {
		c, err := NewClient(origin, token, opts...)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	post := func(c *Client, ref, money, method string, memo *string) (Order, error) {
		return c.CreateOrder(ctx, CreateOrderInput{ExternalOrderID: ref, Money: money, TradeType: method, PaymentContract: memo})
	}
	wantError := func(t *testing.T, err error, kind ErrorKind, code string, status int, unknown bool, reqID string) {
		t.Helper()
		var e *Error
		if !errors.As(err, &e) || e.Kind != kind || e.Code != code || e.HTTPStatus != status ||
			e.OutcomeUnknown != unknown || e.RequestID != reqID || errors.Unwrap(err) != nil {
			t.Fatalf("wrong safe error classification: %v", err)
		}
		if s := fmt.Sprintf("%#v %v", e, e); strings.Contains(s, fixtureHidden) || strings.Contains(s, fixtureA) {
			t.Fatal("private data in error")
		}
	}

	if mode == "untrusted" {
		_, err := newClient(fixtureA).GetOrder(ctx, "no-trust")
		wantError(t, err, TransportError, "transport_failed", 0, false, "")
		return
	}

	c, r, b := newClient(fixtureA), newClient(fixtureRead), newClient(fixtureB)
	t.Run("create replay read and tenant", func(t *testing.T) {
		ref := "store №42 / ? % & 🚀"
		o, err := post(c, ref, "12.30", "", nil)
		if err != nil || o.Created == nil || !*o.Created || o.Status != Waiting ||
			o.TradeID != fixtureTrade || o.Money != "12.30" || o.Amount != "12.309999999999999999" ||
			o.AmountRaw == nil || *o.AmountRaw != "12309999999999999999" || o.Rate != "0.999999999999999999999" ||
			o.PaymentURL != origin+"/pay/checkout/"+fixtureTrade {
			t.Fatalf("exact order not returned: %v", err)
		}
		replay, err := post(c, ref, "12.30", "", nil)
		if err != nil || replay.Created == nil || *replay.Created || replay.TradeID != o.TradeID {
			t.Fatal("expected exact replay")
		}
		_, err = post(c, ref, "12.31", "", nil)
		wantError(t, err, APIError, "intent_conflict", 409, false, fixtureRequestID)
		read, err := r.GetOrder(ctx, ref)
		if err != nil || read.Created != nil || read.ExternalOrderID != ref || read.PaymentURL != o.PaymentURL {
			t.Fatal("scoped get failed")
		}
		_, err = post(r, "read-only", "1.00", "", nil)
		wantError(t, err, APIError, "credential_authentication_failed", 401, false, fixtureRequestID)
		_, err = b.GetOrder(ctx, ref)
		wantError(t, err, APIError, "order_not_found", 404, false, fixtureRequestID)
	})
	t.Run("ETH alias and TON memo", func(t *testing.T) {
		eth, err := post(c, "ETH alias", "12.30", "ethereum.erc20", nil)
		if err != nil || eth.TradeType != "ethereum.eth" || eth.ChainID == nil || *eth.ChainID != 1 {
			t.Fatal("ETH alias changed")
		}
		contract := fixtureTONContract
		for _, scenario := range []struct {
			method   string
			decimals int64
			memo     string
		}{{"ton.gram", 9, fixtureTONMemo}, {"usdt.ton", 6, "48273160"}} {
			ref := "ton-good-" + scenario.method
			ton, err := post(c, ref, "12.30", scenario.method, &contract)
			if err != nil || ton.Memo == nil || *ton.Memo != scenario.memo || ton.MemoRequired == nil || !*ton.MemoRequired ||
				ton.PaymentContract == nil || *ton.PaymentContract != contract || ton.ChainID != nil ||
				ton.Network == nil || *ton.Network != "ton-mainnet" || ton.Decimals == nil || *ton.Decimals != scenario.decimals {
				t.Fatalf("stock TON memo payment was not preserved: %v", err)
			}
			read, err := c.GetOrder(ctx, ref)
			if err != nil || read.Created != nil || read.PaymentURL != ton.PaymentURL || read.Memo == nil || *read.Memo != *ton.Memo {
				t.Fatal("TON GET did not preserve the saved intent")
			}
		}
		for _, ref := range []string{"ton-no-required", "ton-optional", "ton-no-memo", "ton-bad-memo", "ton-bad-network",
			"ton-bad-global", "ton-bad-decimals", "ton-bad-contract", "ton-bad-raw", "ton-bad-link", "ton-bad-master",
			"ton-invalid-crc", "ton-bounceable", "ton-testnet", "ton-masterchain", "ton-wrong-address-raw",
			"ton-missing-address-raw", "ton-wrong-amount-policy", "ton-wrong-matching-policy", "ton-missing-matching-policy"} {
			_, err := post(c, ref, "12.30", "usdt.ton", &contract)
			wantError(t, err, ProtocolError, "invalid_order_response", 201, true, fixtureRequestID)
		}
		_, err = c.GetOrder(ctx, "ton-bad-network")
		wantError(t, err, ProtocolError, "invalid_order_response", 200, false, fixtureRequestID)
		future, err := post(c, "unmodeled-rail", "12.30", "future.example", nil)
		if err != nil || future.TradeType != "future.example" {
			t.Fatal("known TON restriction changed the generic future rail path")
		}
		_, err = post(c, "ton-required", "12.30", "ton.gram", nil)
		wantError(t, err, APIError, "memo_contract_required", 400, false, fixtureRequestID)
		wrongContract := "epusdt-ton-memo-v1"
		_, err = post(c, "ton-accepts-bad-request", "12.30", "ton.gram", &wrongContract)
		wantError(t, err, ProtocolError, "invalid_order_response", 201, true, fixtureRequestID)
	})
	t.Run("unknown outcomes and safe errors", func(t *testing.T) {
		_, err := post(c, "redirect", "12.30", "", nil)
		wantError(t, err, ProtocolError, "unexpected_http_status", 307, true, fixtureRequestID)
		_, err = post(c, "not-ready", "12.30", "", nil)
		wantError(t, err, APIError, "payment_not_ready", 503, false, fixtureRequestID)
		_, err = post(c, "unexpected-error", "12.30", "", nil)
		wantError(t, err, APIError, "unexpected_http_error", 503, true, fixtureRequestID)
		_, err = post(c, "duplicate-id", "12.30", "", nil)
		wantError(t, err, APIError, "unexpected_http_error", 503, true, "")
		_, err = post(c, "unexpected-4xx", "12.30", "", nil)
		wantError(t, err, APIError, "unexpected_http_error", 409, true, fixtureRequestID)
		_, err = post(c, "malformed-4xx", "12.30", "", nil)
		wantError(t, err, APIError, "unexpected_http_error", 403, true, "")
		_, err = post(c, "drop-ack", "12.30", "", nil)
		wantError(t, err, TransportError, "transport_failed", 0, true, "")
		retry, err := post(c, "drop-ack", "12.30", "", nil)
		if err != nil || retry.Created == nil || *retry.Created {
			t.Fatal("caller replay did not reuse saved issue")
		}
		if _, err := c.GetOrder(ctx, "drop-ack"); err != nil {
			t.Fatal("saved order absent after replay")
		}
	})
	t.Run("strict bounded packets and total timeout", func(t *testing.T) {
		for _, ref := range []string{"foreign-link", "foreign-ref", "missing-memo", "numeric-money", "duplicate-json", "unsafe-integer", "fraction-expires"} {
			id := fixtureRequestID
			if ref == "duplicate-json" || ref == "unsafe-integer" || ref == "fraction-expires" {
				id = ""
			}
			_, err := post(c, ref, "12.30", "", nil)
			wantError(t, err, ProtocolError, "invalid_order_response", 201, true, id)
		}
		_, err := post(c, "large", "12.30", "", nil)
		wantError(t, err, ProtocolError, "response_too_large", 201, true, "")
		for _, ref := range []string{"short", "short-no-id", "short-duplicate", "short-combined", "short-malformed"} {
			t.Run(ref, func(t *testing.T) {
				id := ""
				if ref == "short" {
					id = fixtureRequestID
				}
				_, err := post(c, ref, "12.30", "", nil)
				wantError(t, err, TransportError, "transport_failed", 0, true, id)
				if err.Error() != "transport_failed" {
					t.Fatal("late transport error text changed")
				}
			})
		}
		_, err = c.GetOrder(ctx, "short-read")
		wantError(t, err, TransportError, "transport_failed", 0, false, fixtureRequestID)
		quick := newClient(fixtureA, ClientOptions{Timeout: 180 * time.Millisecond})
		_, err = post(quick, "slow", "12.30", "", nil)
		wantError(t, err, TransportError, "transport_failed", 0, true, fixtureRequestID)
	})
}
