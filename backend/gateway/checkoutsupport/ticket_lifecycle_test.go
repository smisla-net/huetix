package checkoutsupport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLifecycleExactDecisionAndRetry(t *testing.T) {
	inspect := lifecycleCommand{action: "inspect"}
	close1 := lifecycleCommand{"close", 0, 1}
	reopen1 := lifecycleCommand{"reopen", 1, 1}
	for _, tc := range []struct {
		name                     string
		cmd                      lifecycleCommand
		revision, eventSeq, last int
		author                   Author
		view                     lifecycleView
		write                    bool
		err                      error
	}{
		{"empty", inspect, 0, 0, 0, "", lifecycleView{}, false, nil},
		{"empty-close", close1, 0, 0, 0, "", lifecycleView{}, false, ErrConflict},
		{"pending", inspect, 0, 0, 1, Buyer, lifecycleView{false, 0, 1, true}, false, nil},
		{"close", close1, 0, 0, 1, Buyer, lifecycleView{true, 1, 1, false}, true, nil},
		{"exact-close-retry", close1, 1, 1, 1, Buyer, lifecycleView{true, 1, 1, false}, false, nil},
		{"no-op-close", lifecycleCommand{"close", 1, 1}, 1, 1, 1, Buyer, lifecycleView{}, false, ErrConflict},
		{"reopen", reopen1, 1, 1, 1, Buyer, lifecycleView{false, 2, 1, true}, true, nil},
		{"exact-reopen-retry", reopen1, 2, 1, 1, Buyer, lifecycleView{false, 2, 1, true}, false, nil},
		{"no-op-reopen", lifecycleCommand{"reopen", 0, 1}, 0, 0, 1, Buyer, lifecycleView{}, false, ErrConflict},
		{"stale-close", close1, 2, 1, 1, Buyer, lifecycleView{}, false, ErrConflict},
		{"stale-reopen", reopen1, 3, 1, 1, Buyer, lifecycleView{}, false, ErrConflict},
		{"new-buyer-message", close1, 0, 0, 2, Buyer, lifecycleView{}, false, ErrConflict},
		{"new-reply", reopen1, 2, 1, 2, Support, lifecycleView{}, false, ErrConflict},
		{"answered", inspect, 2, 1, 2, Support, lifecycleView{false, 2, 2, false}, false, nil},
		{"full", lifecycleCommand{"close", 0, 64}, 0, 0, 64, Support, lifecycleView{}, false, ErrConflict},
		{"full-read", inspect, 0, 0, 64, Support, lifecycleView{false, 0, 64, false}, false, nil},
		{"append-while-closed", inspect, 1, 1, 2, Support, lifecycleView{}, false, ErrUnavailable},
		{"missing-seq", inspect, 1, 0, 1, Buyer, lifecycleView{}, false, ErrUnavailable},
		{"bad-author", inspect, 0, 0, 1, "", lifecycleView{}, false, ErrUnavailable},
		{"unknown-command", lifecycleCommand{"toggle", 0, 1}, 0, 0, 1, Buyer, lifecycleView{}, false, ErrAccess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, write, err := planLifecycle(tc.cmd, tc.revision, tc.eventSeq, tc.last, tc.author)
			if err != tc.err || got != tc.view || write != tc.write {
				t.Fatal("unexpected lifecycle plan")
			}
		})
	}
}

func TestLifecycleCanonicalHeaders(t *testing.T) {
	h := make(http.Header)
	h.Set(LifecycleAction, "inspect")
	if c, ok := parseLifecycleCommand(h); !ok || c != (lifecycleCommand{action: "inspect"}) {
		t.Fatal("inspect")
	}
	h.Set(LifecycleRevision, "0")
	if _, ok := parseLifecycleCommand(h); ok {
		t.Fatal("inspect is not a mutation")
	}
	h.Set(LifecycleAction, "close")
	h.Set(LifecycleLastSeq, "1")
	if c, ok := parseLifecycleCommand(h); !ok || c != (lifecycleCommand{"close", 0, 1}) {
		t.Fatal("canonical close")
	}
	for _, change := range []func(http.Header){
		func(h http.Header) { h.Del(LifecycleAction) },
		func(h http.Header) { h.Add(LifecycleAction, "close") },
		func(h http.Header) { h.Set(LifecycleAction, "reopen,close") },
		func(h http.Header) { h.Add(LifecycleRevision, "0") },
		func(h http.Header) { h.Set(LifecycleRevision, "00") },
		func(h http.Header) { h.Set(LifecycleRevision, "2147483647") },
		func(h http.Header) { h.Set(LifecycleLastSeq, "0") },
		func(h http.Header) { h.Set(LifecycleLastSeq, "01") },
		func(h http.Header) { h.Set(LifecycleLastSeq, "65") },
		func(h http.Header) { h.Add(LifecycleLastSeq, "1") },
		func(h http.Header) { h.Set(OperatorInboxBefore, "") },
		func(h http.Header) { h.Set(OperatorTranscriptAfter, "") },
	} {
		bad := h.Clone()
		change(bad)
		if _, ok := parseLifecycleCommand(bad); ok {
			t.Fatal("noncanonical or ambiguous request admitted")
		}
	}
}

// A simulated store checks only the new handler-to-store contract.
// No PostgreSQL locking, ingress or real session claim is made here.
type lifecycleFixture struct {
	memoryInboxStore
	scope Scope
	open  Opened
	calls int
}

func (s *lifecycleFixture) ticketLifecycle(ctx context.Context, scope Scope, id TicketID, auth StaffAuthorization,
	guest GuestKey, cmd lifecycleCommand) (lifecycleView, error) {
	s.calls++
	if scope != s.scope || id != s.open.ID || auth != nil && (auth(ctx, scope) != nil || guest != (GuestKey{})) ||
		auth == nil && (guest != s.open.Key || cmd.action != "inspect") {
		return lifecycleView{}, ErrAccess
	}
	view, _, err := planLifecycle(cmd, 1, 1, 1, Buyer)
	return view, err
}

func TestLifecycleOwnerGuestSeparation(t *testing.T) {
	a, b, mem, prior := supportTest(t)
	fixture := &lifecycleFixture{memoryInboxStore: memoryInboxStore{mem}, scope: a, open: openSupport(t, prior, a)}
	service, err := New(fixture, prior.checkout)
	if err != nil {
		t.Fatal("fixture")
	}
	auth := 0
	owner := &operatorInboxHTTP{service: service, authorize: func(_ *http.Request, p string) error {
		auth++
		if p != a.Project() {
			return ErrAccess
		}
		return nil
	}}
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.Header.Set(OperatorTranscriptTicket, fixture.open.ID.String())
	req.Header.Set(LifecycleAction, "inspect")
	call := func(scope Scope) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		owner.lifecycleV1(t.Context(), w, req, scope.Project(), scope.Trade())
		return w
	}
	if w := call(b); w.Code != 404 || w.Body.Len() != 0 || fixture.calls != 0 {
		t.Fatal("foreign project reached store")
	}
	auth = 0
	if w := call(a); w.Code != 200 || w.Body.String() != `{"closed":true,"revision":1,"last_seq":1,"waiting":false}`+"\n" || auth != 2 {
		t.Fatal("operator response or repeated authorization")
	}
	req.Header.Set(LifecycleAction, "reopen")
	req.Header.Set(LifecycleRevision, "0")
	req.Header.Set(LifecycleLastSeq, "1")
	if w := call(a); w.Code != 409 || w.Body.String() != `{"code":"support_lifecycle_conflict"}`+"\n" {
		t.Fatal("stale command did not conflict")
	}
	service.checkout = func(context.Context, Scope) (PaymentSummary, error) {
		return PaymentSummary{Method: "usdt.ton", Status: Waiting}, nil
	}
	before := fixture.calls
	if w := call(a); w.Code != 404 || fixture.calls != before {
		t.Fatal("lifecycle widened the mounted checkout methods")
	}
	guest := &guestHTTP{s: service}
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	read := func(scope Scope, key GuestKey) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		guest.lifecycleV1(t.Context(), w, req, scope, fixture.open.ID, key)
		return w
	}
	if w := read(a, fixture.open.Key); w.Code != 200 || w.Body.String() != `{"closed":true}`+"\n" {
		t.Fatal("guest must see only the closure bit")
	}
	if read(b, fixture.open.Key).Code != 404 || read(a, GuestKey{}).Code != 404 {
		t.Fatal("guest scope/capability")
	}
	req.Header.Set(LifecycleAction, "reopen")
	if read(a, fixture.open.Key).Code != 404 {
		t.Fatal("guest mutation header accepted")
	}
}
