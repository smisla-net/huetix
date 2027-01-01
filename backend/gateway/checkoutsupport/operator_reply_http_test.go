package checkoutsupport

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOperatorReplyHTTPIsExactScopeAndReplaySafe(t *testing.T) {
	a, b, store, service := supportTest(t)
	threadA, siblingA, threadB := openSupport(t, service, a), openSupport(t, service, a), openSupport(t, service, b)
	cases := httptest.NewUnstartedServer(nil)
	origin := "https://" + cases.Listener.Addr().String()

	var calls atomic.Int64
	var denyAfter atomic.Int64
	reply, err := NewOperatorReplyHTTP(service, OperatorReplyHTTPConfig{
		Origin: origin,
		Authorize: func(r *http.Request, scope Scope) error {
			n := calls.Add(1)
			exp := denyAfter.Load()
			// Fixture for the injected boundary only. This is not the actual
			// installed owner login/session/CSRF implementation.
			if scope != a || r.Header.Get("X-Fixture-Owner") != "fixture-owner-a" || exp > 0 && n >= exp {
				return ErrAccess
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal("bind test reply handler", err)
	}
	cases.Config.Handler = reply
	cases.StartTLS()
	t.Cleanup(cases.Close)

	route := func(project, trade string) string {
		return operatorReplyPrefix + project + operatorReplyPivot + trade + operatorReplySuffix
	}
	post := func(target, ownerProof, sentOrigin, site string, ticket TicketID, msgKey string) int {
		t.Helper()
		body := fmt.Sprintf(`{"request_key":%q,"text":"reviewed fixture reply"}`, msgKey)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, origin+target, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", sentOrigin)
		req.Header.Set("Sec-Fetch-Site", site)
		req.Header.Set(OperatorReplyTicket, ticket.String())
		if ownerProof != "" {
			req.Header.Set("X-Fixture-Owner", ownerProof)
		}
		resp, err := cases.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		wire, readErr := io.ReadAll(io.LimitReader(resp.Body, 1000))
		closeErr := resp.Body.Close()
		if readErr != nil || closeErr != nil ||
			resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Set-Cookie") != "" ||
			((resp.StatusCode == 404 || resp.StatusCode == 204) && len(wire) != 0) ||
			strings.Contains(string(wire), "reviewed fixture reply") || strings.Contains(string(wire), ticket.String()) {
			t.Fatal("operator reply disclosed contents or identity")
		}
		return resp.StatusCode
	}

	valid := route(a.Project(), a.Trade())
	for _, tc := range []struct {
		target, proof, wantOrigin, site string
		ticket                          TicketID
	}{
		{valid, "", origin, "same-origin", threadA.ID},
		{valid, "fixture-owner-a", "https://elsewhere.example.test", "same-origin", threadA.ID},
		{valid, "fixture-owner-a", origin, "same-site", threadA.ID},
		{valid + "?embedded=ignored", "fixture-owner-a", origin, "same-origin", threadA.ID},
		{route(b.Project(), b.Trade()), "fixture-owner-a", origin, "same-origin", threadB.ID},
		{route(a.Project(), b.Trade()), "fixture-owner-a", origin, "same-origin", threadB.ID},
		{valid, "fixture-owner-a", origin, "same-origin", threadB.ID},
	} {
		if got := post(tc.target, tc.proof, tc.wantOrigin, tc.site, tc.ticket, keyAt(75)); got != 404 {
			t.Fatalf("ineligible operator reply was distinguishable: %d", got)
		}
	}

	// The inner check must still run if initial ownership passed. Revoking
	// between the pre-transaction check and the locked action writes nothing.
	calls.Store(0)
	denyAfter.Store(3)
	if post(valid, "fixture-owner-a", origin, "same-origin", threadA.ID, keyAt(75)) != 404 || calls.Load() != 3 {
		t.Fatal("lost live re-authorization did not block the write")
	}
	denyAfter.Store(0)

	// Exercise the support service's existing unknown-commit replay behavior.
	store.mu.Lock()
	store.loseCommitOnce = true
	store.mu.Unlock()
	if got := post(valid, "fixture-owner-a", origin, "same-origin", threadA.ID, keyAt(75)); got != 503 {
		t.Fatalf("expected ambiguous result, got %d", got)
	}
	if got := post(valid, "fixture-owner-a", origin, "same-origin", threadA.ID, keyAt(75)); got != 204 {
		t.Fatalf("expected exact idempotent reply, got %d", got)
	}
	for i, target := range []struct {
		scope Scope
		ref   Opened
	}{{a, threadA}, {a, siblingA}, {b, threadB}} {
		got, err := service.GuestRead(t.Context(), target.scope, target.ref.ID, target.ref.Key, 0)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if len(got) != 1 || got[0].Author != Support || got[0].Content != "reviewed fixture reply" || got[0].Sequence != 1 {
				t.Fatalf("buyer did not receive exactly the saved staff reply")
			}
		} else if len(got) != 0 {
			t.Fatal("another checkout/ticket received a reply")
		}
	}
}
