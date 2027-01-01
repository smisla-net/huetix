package checkoutsupport

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"
)

const inboxTestOrigin = "https://owner.example.org"

type memoryInboxStore struct{ *memoryStore }

func (s memoryInboxStore) operatorInbox(ctx context.Context, project string, before operatorInboxCursor,
	auth operatorProjectAuthorization) (operatorInboxPage, error) {
	if auth(ctx, project) != nil {
		return operatorInboxPage{}, ErrAccess
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := operatorInboxPage{Items: []operatorInboxItem{}}
	for _, v := range s.byID {
		item := operatorInboxItem{TradeID: v.scope.Trade(), TicketID: v.id.String(), OpenedAt: v.opened, ExpiresAt: v.expires}
		if v.scope.Project() == project && s.now.Before(v.expires) && inboxItemBefore(item, before) {
			p.Items = append(p.Items, item)
		}
	}
	sort.Slice(p.Items, func(i, j int) bool {
		a, b := p.Items[i], p.Items[j]
		return inboxItemBefore(b, operatorInboxCursor{expires: a.ExpiresAt, trade: a.TradeID, ticket: a.TicketID})
	})
	if len(p.Items) > operatorInboxPageSize {
		p.Items = p.Items[:operatorInboxPageSize]
		p.Before = inboxItemCursor(p.Items[len(p.Items)-1])
	}
	return p, nil
}

func inboxListPath(scope Scope) string {
	return operatorInboxPrefix + scope.Project() + operatorInboxPath
}

func inboxReadPath(scope Scope) string {
	return operatorInboxPrefix + scope.Project() + operatorSupportPivot + scope.Trade() + operatorTranscriptPath
}

func inboxCall(t *testing.T, app http.Handler, method, path, ownerProject, ticket string, edit func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	// Model a browser's HTTPS origin-form request, not httptest's
	// absolute-form proxy convenience.
	r.Host = strings.TrimPrefix(inboxTestOrigin, "https://")
	r.TLS = &tls.ConnectionState{}
	r.Header.Set("Origin", inboxTestOrigin)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if ownerProject != "" {
		r.AddCookie(&http.Cookie{Name: "fixture_owner", Value: ownerProject})
		r.Header.Set("X-Huetix-CSRF", "fixture-csrf")
	}
	if ticket != "" {
		r.Header.Set(OperatorTranscriptTicket, ticket)
	}
	if edit != nil {
		edit(r)
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Set-Cookie") != "" {
		t.Fatal("support owner read must not cache or create credentials")
	}
	return w
}

func fixtureInboxAuth(r *http.Request, project string) error {
	c, err := r.Cookie("fixture_owner")
	if err != nil || c.Value != project || r.Header.Get("X-Huetix-CSRF") != "fixture-csrf" {
		return ErrAccess
	}
	return nil
}

func TestOperatorInboxAndTranscriptAAndB(t *testing.T) {
	a, b, m, prior := supportTest(t)
	s, err := New(memoryInboxStore{m}, prior.checkout)
	if err != nil {
		t.Fatal(err)
	}
	ca, cb := openSupport(t, s, a), openSupport(t, s, b)
	for i, f := range []struct {
		scope Scope
		conv  Opened
		body  string
	}{{a, ca, "<b>buyer A plain text</b>"}, {b, cb, "private B transcript"}} {
		if _, err := s.GuestSend(t.Context(), f.scope, f.conv.ID, f.conv.Key, keyAt(i+1), f.body); err != nil {
			t.Fatal("fixture send", err)
		}
	}
	authCalls := 0
	h, err := NewOperatorInboxHTTP(s, OperatorInboxHTTPConfig{Origin: inboxTestOrigin,
		Authorize: func(r *http.Request, p string) error { authCalls++; return fixtureInboxAuth(r, p) }})
	if err != nil {
		t.Fatal(err)
	}
	w := inboxCall(t, h, "POST", inboxListPath(a), a.Project(), "", nil)
	var summaries operatorInboxPage
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &summaries) != nil || len(summaries.Items) != 1 ||
		summaries.Items[0].TicketID != ca.ID.String() || summaries.Items[0].TradeID != a.Trade() ||
		summaries.Before != "" || authCalls != 2 {
		t.Fatal("bounded A inbox needs both checks", w.Code, authCalls)
	}
	for _, private := range []string{b.Project(), b.Trade(), cb.ID.String(), ca.Key.Token(), "buyer A", "transcript", "guest_digest", "request_key", "payment"} {
		if strings.Contains(w.Body.String(), private) {
			t.Fatal("summary leaked private facts")
		}
	}
	w = inboxCall(t, h, "POST", inboxReadPath(a), a.Project(), ca.ID.String(), nil)
	var transcript struct {
		Messages []supportMessage `json:"messages"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &transcript) != nil || len(transcript.Messages) != 1 ||
		transcript.Messages[0].Sequence != 1 || transcript.Messages[0].Author != Buyer ||
		transcript.Messages[0].Content != "<b>buyer A plain text</b>" || strings.Contains(w.Body.String(), "<b>") ||
		authCalls != 5 {
		t.Fatal("authorized plain JSON transcript and locked recheck required")
	}
	w = inboxCall(t, h, "POST", inboxReadPath(a), a.Project(), ca.ID.String(), func(r *http.Request) {
		r.Header.Set(OperatorTranscriptAfter, "1")
	})
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &transcript) != nil || transcript.Messages == nil || len(transcript.Messages) != 0 {
		t.Fatal("bounded transcript continuation must return an explicit empty array")
	}

	for _, c := range []struct {
		name, method, path, project, ticket string
		edit                                func(*http.Request)
	}{
		{"cross-project list", "POST", inboxListPath(b), a.Project(), "", nil},
		{"cross-project read", "POST", inboxReadPath(b), a.Project(), cb.ID.String(), nil},
		{"wrong ticket in valid scope", "POST", inboxReadPath(a), a.Project(), cb.ID.String(), nil},
		{"guest key is not owner", "POST", inboxReadPath(a), "", ca.ID.String(), func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "fixture_guest", Value: ca.Key.Token()}) }},
		{"no csrf", "POST", inboxListPath(a), a.Project(), "", func(r *http.Request) { r.Header.Del("X-Huetix-CSRF") }},
		{"no TLS", "POST", inboxListPath(a), a.Project(), "", func(r *http.Request) { r.TLS = nil }},
		{"wrong origin", "POST", inboxListPath(a), a.Project(), "", func(r *http.Request) { r.Header.Set("Origin", "https://pay.example.org") }},
		{"duplicate selector", "POST", inboxReadPath(a), a.Project(), ca.ID.String(), func(r *http.Request) { r.Header.Add(OperatorTranscriptTicket, ca.ID.String()) }},
		{"invalid page", "POST", inboxReadPath(a), a.Project(), ca.ID.String(), func(r *http.Request) { r.Header.Set(OperatorTranscriptAfter, "01") }},
		{"query carries selectors", "POST", inboxListPath(a) + "?before=1", a.Project(), "", nil},
		{"get is not the owner post envelope", "GET", inboxListPath(a), a.Project(), "", nil},
		{"body", "POST", inboxListPath(a), a.Project(), "", func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader("x")); r.ContentLength = 1 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := inboxCall(t, h, c.method, c.path, c.project, c.ticket, c.edit)
			if w.Code != 404 || w.Body.Len() != 0 {
				t.Fatal("request must have no distinguishable data", w.Code)
			}
		})
	}
	w = inboxCall(t, h, "POST", inboxListPath(b), b.Project(), "", nil)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &summaries) != nil || len(summaries.Items) != 1 ||
		summaries.Items[0].TicketID != cb.ID.String() {
		t.Fatal("B must see only its own topics")
	}
	w = inboxCall(t, h, "POST", inboxReadPath(b), b.Project(), cb.ID.String(), nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "private B transcript") || strings.Contains(w.Body.String(), "buyer A") {
		t.Fatal("B transcript isolated")
	}
}

func TestOperatorInboxContinuesByExactTieBreak(t *testing.T) {
	a, _, m, _ := supportTest(t)
	for i := 1; i <= operatorInboxPageSize+2; i++ {
		ticket, err := ParseTicketID(keyAt(i))
		if err != nil {
			t.Fatal(err)
		}
		m.byID[ticket] = Ticket{scope: a, id: ticket, opened: m.now, expires: m.now.Add(TicketTTL)}
	}
	all := map[string]bool{}
	s := memoryInboxStore{m}
	var before operatorInboxCursor
	for i, size := range []int{operatorInboxPageSize, 2} {
		p, err := s.operatorInbox(t.Context(), a.Project(), before, func(context.Context, string) error { return nil })
		if err != nil || len(p.Items) != size || (p.Before == "") != (i == 1) {
			t.Fatal("explicit bounded continuation")
		}
		for _, item := range p.Items {
			if all[item.TicketID] || !item.ExpiresAt.Equal(m.now.Add(7*24*time.Hour)) {
				t.Fatal("overlapping page or changed TTL")
			}
			all[item.TicketID] = true
		}
		before, err = parseOperatorInboxCursor(p.Before)
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestOperatorLifecycleInboxDoesNotExtendStockWire(t *testing.T) {
	a, _, m, prior := supportTest(t)
	s, err := New(memoryInboxStore{m}, prior.checkout)
	if err != nil {
		t.Fatal(err)
	}
	openSupport(t, s, a)
	h, err := NewOperatorInboxHTTP(s, OperatorInboxHTTPConfig{Origin: inboxTestOrigin, Authorize: fixtureInboxAuth})
	if err != nil {
		t.Fatal(err)
	}
	w := inboxCall(t, h, "POST", inboxListPath(a), a.Project(), "", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), "lifecycle") || strings.Contains(w.Body.String(), "read_receipts") {
		t.Fatal("stock response changed", w.Code)
	}
	for _, mode := range []string{OperatorInboxLifecycleV3, "", "unknown"} {
		w := inboxCall(t, h, "POST", inboxListPath(a), a.Project(), "", func(r *http.Request) {
			r.Header.Set(OperatorInboxProjection, mode)
		})
		if w.Code != 404 || w.Body.Len() != 0 {
			t.Fatal("stock must not serve an explicit lifecycle projection", w.Code)
		}
	}
}
