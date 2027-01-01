package checkoutsupport

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type supportHTTPFixture struct {
	server *httptest.Server
	origin string
}

func supportTLSTest(t *testing.T, s *Service, a, b Scope) supportHTTPFixture {
	t.Helper()
	u := httptest.NewUnstartedServer(nil)
	origin := "https://" + u.Listener.Addr().String()
	handler, err := NewGuestHTTP(s, GuestHTTPConfig{
		Origin: origin,
		Resolve: func(_ context.Context, trade string) (Scope, error) {
			switch trade {
			case a.Trade():
				return a, nil
			case b.Trade():
				return b, nil
			default:
				return Scope{}, ErrAccess
			}
		},
		Admit: func(context.Context, Scope) error { return nil },
	})
	if err != nil {
		t.Fatal("HTTPS handler", err)
	}
	u.Config.Handler = handler
	u.StartTLS()
	t.Cleanup(u.Close)
	return supportHTTPFixture{u, origin}
}

func (f supportHTTPFixture) send(t *testing.T, method, target, origin, body string, cookies ...*http.Cookie) (int, string, *http.Response) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, f.origin+target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	r, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	bs, err := io.ReadAll(io.LimitReader(r.Body, 100000))
	err = errors.Join(err, r.Body.Close())
	if err != nil {
		t.Fatal(err)
	}
	if r.Header.Get("Cache-Control") != "no-store" || r.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("public hygiene")
	}
	return r.StatusCode, string(bs), r
}

func supportPath(s Scope) string { return supportPathPrefix + s.Trade() + "/support/" }
func supportBody(i int, text string) string {
	return `{"request_key":"` + keyAt(i) + `","text":"` + text + `"}`
}

func openOverTLS(t *testing.T, f supportHTTPFixture, s Scope) *http.Cookie {
	t.Helper()
	status, body, r := f.send(t, http.MethodPost, supportPath(s)+"open", f.origin, "")
	cookies := r.Cookies()
	if status != http.StatusCreated || len(cookies) != 1 || body != "{\"opened\":true}\n" {
		t.Fatalf("open TLS status=%d", status)
	}
	c := cookies[0]
	if c.Name != supportCookieName || !c.Secure || !c.HttpOnly || c.Domain != "" || c.Path != supportPath(s) || c.SameSite != http.SameSiteStrictMode ||
		c.MaxAge != int(TicketTTL.Seconds()) || strings.Contains(body, c.Value) {
		t.Fatal("cookie escaped its intended transport")
	}
	return c
}

func TestDormantGuestHTTPOriginPathAndCapability(t *testing.T) {
	a, b, _, s := supportTest(t)
	f := supportTLSTest(t, s, a, b)
	p, pathB := supportPath(a), supportPath(b)
	one, shared, newB := openOverTLS(t, f, a), openOverTLS(t, f, a), openOverTLS(t, f, b)
	r, _, resp := f.send(t, http.MethodPost, p+"open", f.origin, "", one)
	if r != http.StatusOK || len(resp.Cookies()) != 0 {
		t.Fatal("same browser refreshed into a new ticket")
	}
	if r, _, _ := f.send(t, http.MethodPost, p+"messages", "https://sibling.test", supportBody(1, "x"), one); r != http.StatusNotFound {
		t.Fatal("bad origin")
	}
	if r, _, _ := f.send(t, http.MethodPost, p+"messages", "", supportBody(1, "x"), one); r != http.StatusNotFound {
		t.Fatal("absent origin")
	}
	if r, _, _ := f.send(t, http.MethodPost, p+"messages", f.origin, supportBody(1, "Buyer A only"), one); r != http.StatusOK {
		t.Fatal("A message denied")
	}
	if r, data, _ := f.send(t, http.MethodGet, p+"messages", f.origin, "", one); r != http.StatusOK || !strings.Contains(data, "Buyer A only") || strings.Contains(data, one.Value) {
		t.Fatal("A message state")
	}
	for _, trial := range []struct {
		p    string
		c    []*http.Cookie
		want int
	}{
		{pathB + "messages", []*http.Cookie{one}, http.StatusNotFound},
		{p + "messages", []*http.Cookie{newB}, http.StatusNotFound},
		{p + "messages", nil, http.StatusNotFound},
		{p + "messages", []*http.Cookie{one, shared}, http.StatusNotFound},
		{p + "%6dessages", []*http.Cookie{one}, http.StatusNotFound},
		{p + "messages?after=0&after=1", []*http.Cookie{one}, http.StatusBadRequest},
	} {
		if st, data, _ := f.send(t, http.MethodGet, trial.p, f.origin, "", trial.c...); st != trial.want || strings.Contains(data, "Buyer A only") {
			t.Fatalf("bad ingress response %d", st)
		}
	}
	if r, data, _ := f.send(t, http.MethodGet, p+"messages", f.origin, "", shared); r != http.StatusOK || data != "{\"messages\":[]}\n" {
		t.Fatal("same invoice another browser leaked")
	}
	if r, _, _ := f.send(t, http.MethodPost, p+"messages", f.origin, `{"request_key":"`+keyAt(2)+`","text":"x","text":"y"}`, one); r != http.StatusBadRequest {
		t.Fatal("duplicate key parser")
	}
	if r, _, _ := f.send(t, http.MethodPost, p+"messages", f.origin, `{"request_key":"`+keyAt(2)+`","text":"x","project_id":"spoof"}`, one); r != http.StatusBadRequest {
		t.Fatal("buyer-provided project override")
	}
	if r, _, _ := f.send(t, http.MethodPost, p+"messages", f.origin, supportBody(1, "different body"), one); r != http.StatusConflict {
		t.Fatal("changed retry accepted")
	}
	if r, data, _ := f.send(t, http.MethodGet, p+"messages?after=1", f.origin, "", one); r != http.StatusOK || data != "{\"messages\":[]}\n" {
		t.Fatal("cursor page")
	}
}

// A service-level resolver refusal happens before it knows whether a
// syntactically admitted invoice or cookie belongs to this visitor.
func TestGuestHTTPPrelookupPressureKeepsTicketAndDraft(t *testing.T) {
	const origin = "https://checkout.example.org"
	a, b, _, s := supportTest(t)
	one, other := openSupport(t, s, a), openSupport(t, s, b)
	cookie := func(o Opened) *http.Cookie {
		return &http.Cookie{Name: supportCookieName, Value: o.ID.String() + "." + o.Key.Token()}
	}
	const missing = "CCCCCCCCCCCCCCCCCC"
	missingPath := supportPathPrefix + missing + "/support/"
	var resolveErr error
	var resolveScope Scope
	resolved, admitted := 0, 0
	h, err := NewGuestHTTP(s, GuestHTTPConfig{
		Origin: origin,
		Resolve: func(_ context.Context, trade string) (Scope, error) {
			resolved++
			if resolveErr != nil {
				return resolveScope, resolveErr
			}
			if trade == a.Trade() {
				return a, nil
			}
			return Scope{}, ErrAccess
		},
		Admit: func(context.Context, Scope) error { admitted++; return nil },
	})
	if err != nil {
		t.Fatal("guest fixture did not mount")
	}
	visit := func(method, path, requestOrigin, payload string, c *http.Cookie, priorLookup bool) *httptest.ResponseRecorder {
		t.Helper()
		before := resolved
		req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(payload))
		req.Host = strings.TrimPrefix(origin, "https://")
		req.TLS = &tls.ConnectionState{}
		if requestOrigin != "" {
			req.Header.Set("Origin", requestOrigin)
		}
		if payload != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if c != nil {
			req.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		want := before
		if priorLookup {
			want++
		}
		if resolved != want || w.Header().Get("Set-Cookie") != "" ||
			w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Fatal("unexpected lookup, capability issuance or cache state")
		}
		return w
	}
	path := supportPath(a)
	draft := supportBody(11, "keep this draft")
	assertError := func(w *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if w.Code != status || w.Body.String() != "{\"code\":\""+code+"\"}\n" {
			t.Fatalf("unexpected guest response status %d, want %d", w.Code, status)
		}
	}
	for _, want := range []struct {
		err    error
		status int
		code   string
	}{
		{ErrCapacity, http.StatusTooManyRequests, "support_capacity"},
		{ErrUnavailable, http.StatusServiceUnavailable, "support_unavailable"},
	} {
		resolveErr = want.err
		assertError(visit(http.MethodPost, path+"open", origin, "", nil, true), want.status, want.code)
		assertError(visit(http.MethodPost, missingPath+"open", origin, "", nil, true), want.status, want.code)
		assertError(visit(http.MethodGet, path+"messages", "", "", cookie(one), true), want.status, want.code)
		assertError(visit(http.MethodGet, path+"messages", "", "", cookie(other), true), want.status, want.code)
		assertError(visit(http.MethodGet, missingPath+"messages", "", "", cookie(one), true), want.status, want.code)
		assertError(visit(http.MethodPost, path+"messages", origin, draft, cookie(one), true), want.status, want.code)
		assertError(visit(http.MethodPost, path+"messages", "https://sibling.example.org", draft, cookie(one), false), http.StatusNotFound, "support_not_found")
		assertError(visit(http.MethodGet, path+"messages", "", "", nil, false), http.StatusNotFound, "support_not_found")
	}
	resolveScope, resolveErr = a, ErrCapacity
	assertError(visit(http.MethodGet, path+"messages", "", "", cookie(one), true), http.StatusNotFound, "support_not_found")
	resolveScope, resolveErr = Scope{}, errors.New("private lookup error")
	assertError(visit(http.MethodGet, path+"messages", "", "", cookie(one), true), http.StatusNotFound, "support_not_found")
	if admitted != 0 {
		t.Fatal("pre-lookup failure reached project admission")
	}
	resolveErr = nil
	assertError(visit(http.MethodGet, missingPath+"messages", "", "", cookie(one), true), http.StatusNotFound, "support_not_found")
	assertError(visit(http.MethodGet, path+"messages", "", "", cookie(other), true), http.StatusNotFound, "support_not_found")
	w := visit(http.MethodGet, path+"messages", "", "", cookie(one), true)
	if w.Code != http.StatusOK || w.Body.String() != "{\"messages\":[]}\n" {
		t.Fatal("transient refusal wrote or lost a ticket")
	}
	// Only an explicit retry of the same payload and request key is sent.
	for range 2 {
		if w := visit(http.MethodPost, path+"messages", origin, draft, cookie(one), true); w.Code != http.StatusOK {
			t.Fatal("explicit retry failed")
		}
	}
	messages, err := s.GuestRead(t.Context(), a, one.ID, one.Key, 0)
	if err != nil || len(messages) != 1 || messages[0].Content != "keep this draft" {
		t.Fatal("same-intent retry did not leave exactly one message")
	}
}
