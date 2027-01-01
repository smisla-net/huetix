package checkoutsupport

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

const receiptBuyerOrigin = "https://checkout.example.org"

type receiptPair struct {
	buyer, owner, messages http.Handler
	proofs                 map[TicketID]string
}

func receiptGuestBase(t *testing.T, s *Service, a, b Scope) http.Handler {
	t.Helper()
	guest, err := NewGuestHTTP(s, GuestHTTPConfig{
		Origin: receiptBuyerOrigin,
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
		t.Fatal("guest admission")
	}
	return guest
}

func receiptHandlers(t *testing.T, s *Service, a, b Scope, auth func(*http.Request, string) error) receiptPair {
	t.Helper()
	guest := receiptGuestBase(t, s, a, b)
	owner, err := NewOperatorInboxHTTP(s, OperatorInboxHTTPConfig{Origin: inboxTestOrigin, Authorize: auth})
	if err != nil {
		t.Fatal("owner admission")
	}
	var pair *GuestReadReceiptPair
	switch store := s.store.(type) {
	case *PostgresStore:
		pair, err = store.AdmitGuestReadReceipts(t.Context(), true, receiptBuyerOrigin, guest)
	case *receiptProbe:
		pair, err = admitGuestReadReceipts(t.Context(), true, receiptBuyerOrigin, guest, store)
	default:
		t.Fatal("unknown receipt fixture")
	}
	messages, buyerRead := pair.Handlers()
	if err != nil || messages == nil || buyerRead == nil {
		t.Fatal("buyer receipt pair")
	}
	ownerRead, err := NewReadReceiptHTTP(owner)
	if err != nil {
		t.Fatal("owner receipt adapter")
	}
	return receiptPair{buyer: buyerRead, owner: ownerRead, messages: messages, proofs: make(map[TicketID]string)}
}

// Capture proof only from the authenticated page shown to this tab.
// Never refetch or mint proof automatically when sending an acknowledgement.
func (p receiptPair) observe(t *testing.T, scope Scope, ticket Opened) {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, supportPath(scope)+"messages", nil)
	r.Host, r.TLS = strings.TrimPrefix(receiptBuyerOrigin, "https://"), &tls.ConnectionState{}
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.AddCookie(&http.Cookie{Name: supportCookieName, Value: ticket.ID.String() + "." + ticket.Key.Token()})
	legacy := httptest.NewRecorder()
	p.messages.ServeHTTP(legacy, r)
	r.Header.Set(GuestReadProofHeader, guestProofVersion)
	w := httptest.NewRecorder()
	p.messages.ServeHTTP(w, r)
	values := w.Header().Values(GuestReadProofHeader)
	if legacy.Code != 200 || legacy.Header().Get(GuestReadProofHeader) != "" || w.Code != 200 ||
		w.Header().Get("Cache-Control") != "no-store" || legacy.Body.String() != w.Body.String() ||
		len(values) != 1 || len(values[0]) < guestProofMinBytes || len(values[0]) > guestProofMaxBytes {
		t.Fatal("legacy wire changed or proof missing")
	}
	p.proofs[ticket.ID] = values[0]
	r.Header.Add(GuestReadProofHeader, guestProofVersion)
	bad := httptest.NewRecorder()
	p.messages.ServeHTTP(bad, r)
	if bad.Code != 404 || bad.Header().Get(GuestReadProofHeader) != "" {
		t.Fatal("ambiguous opt-in")
	}
}

func (p receiptPair) selected(id TicketID, method, seqs string) string {
	parts := strings.Split(p.proofs[id], ".")
	if len(parts) < 4 || len(parts)%2 != 0 {
		return ""
	}
	out := strings.Join(parts[:4], ".")
	if method == http.MethodGet {
		return out
	}
	for _, selected := range strings.Split(seqs, ",") {
		found := false
		for i := 4; i < len(parts); i += 2 {
			if parts[i] == selected {
				out += "." + selected + "." + parts[i+1]
				found = true
				break
			}
		}
		if !found {
			return ""
		}
	}
	return out
}

func (p receiptPair) call(t *testing.T, reader Author, scope Scope, ticket Opened, method, seqs string,
	edit func(*http.Request), want int) string {
	t.Helper()
	h, origin := p.buyer, receiptBuyerOrigin
	path := supportPath(scope) + "read"
	if reader == Support {
		h, origin = p.owner, inboxTestOrigin
		path = operatorInboxPrefix + scope.Project() + operatorSupportPivot + scope.Trade() + "/read"
	}
	r := httptest.NewRequestWithContext(t.Context(), method, path, nil)
	r.Host = strings.TrimPrefix(origin, "https://")
	r.TLS = &tls.ConnectionState{}
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if method == "POST" {
		r.Header.Set("Origin", origin)
	}
	if reader == Buyer {
		if proof := p.selected(ticket.ID, method, seqs); proof != "" {
			r.Header.Set(GuestReadProofHeader, proof)
		}
		r.AddCookie(&http.Cookie{Name: supportCookieName, Value: ticket.ID.String() + "." + ticket.Key.Token()})
	} else {
		r.AddCookie(&http.Cookie{Name: "fixture_owner", Value: scope.Project()})
		r.Header.Set("X-Huetix-CSRF", "fixture-csrf")
		r.Header.Set(OperatorTranscriptTicket, ticket.ID.String())
	}
	if seqs != "" {
		r.Header.Set(ReadReceiptHeader, seqs)
	}
	if edit != nil {
		edit(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Set-Cookie") != "" ||
		w.Header().Get("Referrer-Policy") != "no-referrer" || want != 200 && w.Body.Len() != 0 {
		t.Fatalf("receipt envelope: got %d, want %d", w.Code, want)
	}
	if want == 200 {
		var got struct {
			Receipts []readReceipt `json:"receipts"`
		}
		if w.Header().Get("Content-Type") != "application/json" || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Receipts == nil {
			t.Fatal("missing receipt list")
		}
		wire, err := json.Marshal(got)
		if err != nil || string(wire)+"\n" != w.Body.String() {
			t.Fatal("receipt response contained unapproved fields")
		}
	}
	return w.Body.String()
}

// This double tests only the HTTP authority handoff. PostgreSQL owns
// atomic batch validation, timestamps, replay behavior and retention.
type receiptProbe struct {
	memoryInboxStore
	calls, probes int
	denyReceipt   bool
	incoming      Author
	visible       []uint64
}

func (p *receiptProbe) checkReceiptV2(context.Context) error {
	p.probes++
	if p.denyReceipt {
		return ErrUnavailable
	}
	return nil
}

func (p *receiptProbe) Within(ctx context.Context, scope Scope, id TicketID, fn func(*Ticket, time.Time) error) error {
	return p.memoryInboxStore.Within(ctx, scope, id, func(t *Ticket, at time.Time) error {
		t.webEpoch = 1 // synthetic fixture only
		return fn(t, at)
	})
}

func (p *receiptProbe) readReceipts(ctx context.Context, a receiptAccess, seqs []uint64) ([]readReceipt, error) {
	p.calls++
	p.incoming, p.visible = a.incoming, seqs
	t, ok := p.byID[a.id]
	if !ok || a.scope != t.scope || a.check(ctx, t.digest[:]) != nil ||
		a.proof.verify(1, p.now, t.expires, a.incoming, seqs) != nil {
		return nil, ErrAccess
	}
	out := make([]readReceipt, 0, len(seqs))
	for _, seq := range seqs {
		out = append(out, readReceipt{Seq: seq, ReadAt: p.now})
	}
	if a.check(ctx, t.digest[:]) != nil {
		return nil, ErrAccess
	}
	return out, nil
}

func TestReadReceiptHTTPAuthorityAndWire(t *testing.T) {
	a, b, m, prior := supportTest(t)
	store := &receiptProbe{memoryInboxStore: memoryInboxStore{m}}
	s, err := New(store, prior.checkout)
	if err != nil {
		t.Fatal("service")
	}
	one, two, other := openSupport(t, s, a), openSupport(t, s, a), openSupport(t, s, b)
	if _, err := s.GuestSend(t.Context(), a, one.ID, one.Key, keyAt(1), "buyer A only"); err != nil {
		t.Fatal("guest message")
	}
	if _, err := s.StaffSend(t.Context(), a, one.ID, func(context.Context, Scope) error { return nil },
		keyAt(2), "reply"); err != nil {
		t.Fatal("reply")
	}
	ownerChecks := 0
	denyAt := 0
	p := receiptHandlers(t, s, a, b, func(r *http.Request, project string) error {
		ownerChecks++
		if ownerChecks == denyAt {
			return ErrAccess
		}
		return fixtureInboxAuth(r, project)
	})
	p.observe(t, a, one)
	p.observe(t, a, two)
	p.call(t, Buyer, a, one, "POST", "2", func(r *http.Request) { r.Header.Del(GuestReadProofHeader) }, 404)
	p.call(t, Buyer, a, one, "GET", "", func(r *http.Request) {
		r.Header.Set(GuestReadProofHeader, p.selected(two.ID, "GET", ""))
	}, 404)
	p.call(t, Support, a, one, "GET", "", func(r *http.Request) {
		r.Header.Set(GuestReadProofHeader, p.selected(one.ID, "GET", ""))
	}, 404)
	if body := p.call(t, Buyer, a, one, "GET", "", nil, 200); body != "{\"receipts\":[]}\n" ||
		store.visible != nil || store.incoming != Support {
		t.Fatal("buyer must only observe with GET")
	}
	p.call(t, Support, a, one, "POST", "1,3,64", nil, 200)
	if ownerChecks != 3 || store.incoming != Buyer || len(store.visible) != 3 ||
		store.visible[0] != 1 || store.visible[1] != 3 || store.visible[2] != 64 {
		t.Fatal("wrong authority, recheck, or inferred visibility")
	}
	p.call(t, Buyer, a, one, "POST", "2", nil, 200)
	if store.incoming != Support || len(store.visible) != 1 || store.visible[0] != 2 {
		t.Fatal("wrong buyer capability")
	}
	mixed := one
	mixed.Key = two.Key
	p.call(t, Buyer, a, mixed, "POST", "2", nil, 404)
	p.call(t, Buyer, a, other, "GET", "", nil, 404)
	p.call(t, Support, a, other, "GET", "", nil, 404)
	denyAt = ownerChecks + 2
	p.call(t, Support, a, one, "POST", "1", nil, 404)
	denyAt = ownerChecks + 3
	p.call(t, Support, a, one, "POST", "1", nil, 404)
	before := store.calls
	for _, role := range []Author{Buyer, Support} {
		for _, raw := range []string{"", "0", "1,0", "2,2", "2,1", "01", "+1", "1 ", "1,,3", "1, 3", "1,65", "*", "1,",
			strings.Repeat("1,", 128)} {
			p.call(t, role, a, one, "POST", raw, nil, 404)
		}
		p.call(t, role, a, one, "GET", "1", nil, 404)
		p.call(t, role, a, one, "PATCH", "1", nil, 404)
		for _, edit := range []func(*http.Request){
			func(r *http.Request) { r.Header.Add(ReadReceiptHeader, "2") },
			func(r *http.Request) { r.Header.Del("Origin") },
			func(r *http.Request) { r.Header.Set("Origin", "https://other.example.org") },
			func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
			func(r *http.Request) { r.Header.Set(OperatorTranscriptAfter, "0") },
			func(r *http.Request) { r.URL.RawQuery = "read=1" },
			func(r *http.Request) { r.ContentLength = 1 },
			func(r *http.Request) { r.TLS = nil },
			func(r *http.Request) { r.Header.Del("Cookie") },
		} {
			incoming := "1"
			if role == Buyer {
				incoming = "2"
			}
			p.call(t, role, a, one, "POST", incoming, edit, 404)
		}
	}
	p.call(t, Buyer, a, one, "POST", "2", func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: supportCookieName, Value: two.ID.String() + "." + two.Key.Token()})
	}, 404)
	p.call(t, Support, a, one, "GET", "", func(r *http.Request) { r.Header.Del("X-Huetix-CSRF") }, 404)
	p.call(t, Support, a, one, "POST", "1", func(r *http.Request) {
		r.Header.Add(OperatorTranscriptTicket, two.ID.String())
	}, 404)
	if store.calls != before {
		t.Fatal("refused request reached the store")
	}
	seqs := make([]string, MaxMessagesPerTicket)
	for i := range seqs {
		seqs[i] = strconv.Itoa(i + 1)
	}
	p.call(t, Support, a, one, "POST", strings.Join(seqs, ","), nil, 200)
	if len(store.visible) != MaxMessagesPerTicket {
		t.Fatal("complete canonical visible batch")
	}
}

func TestReadReceiptRequiresExistingAdmittedHandler(t *testing.T) {
	a, b, m, prior := supportTest(t)
	if _, err := NewReadReceiptHTTP(http.NotFoundHandler()); err != ErrUnavailable {
		t.Fatal("unrelated handler admitted")
	}
	stock, err := NewGuestHTTP(prior, GuestHTTPConfig{
		Origin: receiptBuyerOrigin, Admit: func(context.Context, Scope) error { return nil },
		Resolve: func(context.Context, string) (Scope, error) { return a, nil },
	})
	if err != nil {
		t.Fatal("stock guest")
	}
	if _, err := NewReadReceiptHTTP(stock); err != ErrUnavailable {
		t.Fatal("missing store cannot manufacture empty read receipts")
	}
	probe := &receiptProbe{memoryInboxStore: memoryInboxStore{m}}
	s, err := New(probe, func(context.Context, Scope) (PaymentSummary, error) {
		return PaymentSummary{Method: "usdt.ton", Status: Waiting}, nil
	})
	if err != nil {
		t.Fatal("service")
	}
	one := openSupport(t, prior, a)
	p := receiptHandlers(t, s, a, b, fixtureInboxAuth)
	p.call(t, Support, a, one, "GET", "", nil, 404)
	p.buyer.(*readReceiptHTTP).ingress = func(*http.Request) bool { return false }
	p.call(t, Buyer, a, one, "POST", "2", nil, 404)
	if probe.calls != 0 {
		t.Fatal("no fallback from unqualified order or denied ingress")
	}
}

func receiptSnapshotCall(t *testing.T, h http.Handler, a Scope, ticket Opened, optIn bool) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, supportPath(a)+"messages", nil)
	r.Host, r.TLS = strings.TrimPrefix(receiptBuyerOrigin, "https://"), &tls.ConnectionState{}
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.AddCookie(&http.Cookie{Name: supportCookieName, Value: ticket.ID.String() + "." + ticket.Key.Token()})
	if optIn {
		r.Header.Set(GuestReadProofHeader, guestProofVersion)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestReceiptPairServerAndClientAdmission(t *testing.T) {
	a, b, m, prior := supportTest(t)
	ctx := t.Context()
	store := &receiptProbe{memoryInboxStore: memoryInboxStore{m}}
	s, err := New(store, prior.checkout)
	if err != nil {
		t.Fatal("service")
	}
	one := openSupport(t, s, a)
	base := receiptGuestBase(t, s, a, b)
	requested := receiptSnapshotCall(t, base, a, one, true)
	legacy := receiptSnapshotCall(t, base, a, one, false)
	if requested.Code != 200 || requested.Header().Get(GuestReadProofHeader) != "" ||
		requested.Body.String() != legacy.Body.String() || store.probes != 0 {
		t.Fatal("client alone changed legacy response or queried admission")
	}
	if pair, err := admitGuestReadReceipts(ctx, false, receiptBuyerOrigin, base, store); pair != nil || err != nil || store.probes != 0 {
		t.Fatal("OFF must not query or create a pair")
	}
	var empty GuestReadReceiptPair
	if pages, read := empty.Handlers(); pages != nil || read != nil {
		t.Fatal("zero pair granted handlers")
	}
	if h, err := NewReadReceiptHTTP(base); h != nil || err != ErrUnavailable {
		t.Fatal("raw base issued an independent buyer handler")
	}
	peer := &receiptProbe{memoryInboxStore: memoryInboxStore{m}}
	for _, tc := range []struct {
		origin string
		store  *receiptProbe
	}{
		{receiptBuyerOrigin, peer}, {"https://different.example.org", store},
		{receiptBuyerOrigin + "/", store}, {"https://invalid@checkout.example.org", store},
	} {
		if pair, err := admitGuestReadReceipts(ctx, true, tc.origin, base, tc.store); pair != nil || err != ErrUnavailable {
			t.Fatal("mismatched store or origin admitted")
		}
	}
	if store.probes != 0 || peer.probes != 0 {
		t.Fatal("mismatch reached storage")
	}
	store.denyReceipt = true
	if pair, err := admitGuestReadReceipts(ctx, true, receiptBuyerOrigin, base, store); pair != nil ||
		err != ErrUnavailable || store.probes != 1 {
		t.Fatal("unverified store issued a pair")
	}
	store.denyReceipt = false
	owner, err := NewOperatorInboxHTTP(s, OperatorInboxHTTPConfig{Origin: inboxTestOrigin, Authorize: fixtureInboxAuth})
	if err != nil {
		t.Fatal("operator")
	}
	operator, err := NewReadReceiptHTTP(owner)
	if err != nil || operator == nil || store.probes != 1 {
		t.Fatal("independent owner adapter required guest admission")
	}
	ownerOnly := receiptPair{owner: operator}
	ownerOnly.call(t, Support, a, one, "GET", "", nil, 200)
	pair, err := admitGuestReadReceipts(ctx, true, receiptBuyerOrigin, base, store)
	pages, read := pair.Handlers()
	if err != nil || pages == nil || read == nil || store.probes != 2 {
		t.Fatal("approved pair")
	}
	for _, tc := range []struct {
		h          http.Handler
		want, mint bool
	}{{base, true, false}, {pages, false, false}, {pages, true, true}} {
		w := receiptSnapshotCall(t, tc.h, a, one, tc.want)
		if w.Code != 200 || w.Body.String() != legacy.Body.String() ||
			(w.Header().Get(GuestReadProofHeader) != "") != tc.mint {
			t.Fatal("only paired, explicitly opted-in snapshots mint")
		}
	}
	// Pairing must not replace the original transport decision.
	guarded := receiptGuestBase(t, s, a, b)
	guarded.(*guestHTTP).ingressAdmitted = func(*http.Request) bool { return false }
	strict, err := admitGuestReadReceipts(ctx, true, receiptBuyerOrigin, guarded, store)
	snap, ack := strict.Handlers()
	if err != nil || snap == nil || ack == nil {
		t.Fatal("guarded pair")
	}
	if w := receiptSnapshotCall(t, snap, a, one, true); w.Code != 404 || w.Header().Get(GuestReadProofHeader) != "" {
		t.Fatal("pair changed trusted ingress")
	}
}
