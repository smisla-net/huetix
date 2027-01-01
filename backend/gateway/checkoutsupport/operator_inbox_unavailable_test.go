package checkoutsupport

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The adapter must never turn a read failure into an empty inbox or release a
// partial page/transcript. The fixture fails after real scoped fixture reads.
type interruptedInboxStore struct {
	memoryInboxStore
	broken         bool
	pages, threads int
}

var errInboxFixtureRead = errors.New("private fixture store diagnostic")

func (s *interruptedInboxStore) operatorInbox(ctx context.Context, project string, before operatorInboxCursor,
	auth operatorProjectAuthorization) (operatorInboxPage, error) {
	s.pages++
	p, err := s.memoryInboxStore.operatorInbox(ctx, project, before, auth)
	if err == nil && s.broken {
		return p, errInboxFixtureRead
	}
	return p, err
}

func (s *interruptedInboxStore) Within(ctx context.Context, scope Scope, ticket TicketID, fn func(*Ticket, time.Time) error) error {
	s.threads++
	if err := s.memoryStore.Within(ctx, scope, ticket, fn); err != nil {
		return err
	}
	if s.broken {
		return errInboxFixtureRead
	}
	return nil
}

func TestOperatorInboxNeverLabelsAReadFailureAsEmpty(t *testing.T) {
	a, b, memory, prior := supportTest(t)
	store := &interruptedInboxStore{memoryInboxStore: memoryInboxStore{memory}}
	s, err := New(store, prior.checkout)
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewOperatorInboxHTTP(s, OperatorInboxHTTPConfig{Origin: inboxTestOrigin, Authorize: fixtureInboxAuth})
	if err != nil {
		t.Fatal(err)
	}
	empty := inboxCall(t, h, http.MethodPost, inboxListPath(a), a.Project(), "", nil)
	if empty.Code != http.StatusOK || strings.TrimSpace(empty.Body.String()) != `{"items":[]}` {
		t.Fatal("only a successful current scoped query may mean no conversations")
	}
	ta, tb := openSupport(t, s, a), openSupport(t, s, b)
	if _, err := s.GuestSend(t.Context(), a, ta.ID, ta.Key, keyAt(12), "private A fixture text"); err != nil {
		t.Fatal("A message")
	}
	if _, err := s.GuestSend(t.Context(), b, tb.ID, tb.Key, keyAt(13), "private B fixture text"); err != nil {
		t.Fatal("B message")
	}

	store.broken = true
	for _, request := range []struct{ path, ticket, bodyField string }{
		{inboxListPath(a), "", `"items"`},
		{inboxReadPath(a), ta.ID.String(), `"messages"`},
	} {
		failed := inboxCall(t, h, http.MethodPost, request.path, a.Project(), request.ticket, nil)
		if failed.Code != http.StatusServiceUnavailable || strings.TrimSpace(failed.Body.String()) != `{"code":"support_unavailable"}` ||
			strings.Contains(failed.Body.String(), request.bodyField) {
			t.Fatal("failed read emitted empty or partial conversation data instead of retry state")
		}
	}
	pages, threads := store.pages, store.threads
	for _, request := range []struct{ path, ticket string }{
		{inboxListPath(a), ""},
		{inboxReadPath(a), ta.ID.String()},
	} {
		denied := inboxCall(t, h, http.MethodPost, request.path, b.Project(), request.ticket, nil)
		if denied.Code != http.StatusNotFound || denied.Body.Len() != 0 {
			t.Fatal("unauthorized project learned support availability")
		}
	}
	if store.pages != pages || store.threads != threads {
		t.Fatal("different project reached the inbox or transcript store")
	}
	wrong := inboxCall(t, h, http.MethodPost, inboxReadPath(a), a.Project(), tb.ID.String(), nil)
	if wrong.Code != http.StatusNotFound || wrong.Body.Len() != 0 {
		t.Fatal("a foreign ticket must stay indistinguishable from not found during a failure")
	}

	store.broken = false
	for _, request := range []struct {
		scope        Scope
		ticket, text string
	}{{a, ta.ID.String(), "private A fixture text"}, {b, tb.ID.String(), "private B fixture text"}} {
		again := inboxCall(t, h, http.MethodPost, inboxReadPath(request.scope), request.scope.Project(), request.ticket, nil)
		if again.Code != http.StatusOK || !strings.Contains(again.Body.String(), request.text) ||
			strings.Count(again.Body.String(), "fixture text") != 1 {
			t.Fatal("retry did not recover exactly the original owned conversation")
		}
	}
}
