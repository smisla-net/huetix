package checkoutsupport

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type memoryStore struct {
	mu             sync.Mutex
	now            time.Time
	byID           map[TicketID]Ticket
	loseCommitOnce bool
}

func (s *memoryStore) Insert(_ context.Context, t Ticket, ttl time.Duration, limit int) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.byID[t.id]; exists {
		return time.Time{}, ErrUnavailable
	}
	count := 0
	for _, old := range s.byID {
		if old.scope == t.scope && s.now.Before(old.expires) {
			count++
		}
	}
	if count >= limit {
		return time.Time{}, ErrCapacity
	}
	t.opened = s.now
	t.expires = s.now.Add(ttl)
	s.byID[t.id] = t
	return t.opened, nil
}

func (s *memoryStore) Within(_ context.Context, scope Scope, id TicketID, fn func(*Ticket, time.Time) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, exists := s.byID[id]
	if !exists || old.scope != scope {
		return ErrAccess
	}
	old.messages = append([]savedMessage(nil), old.messages...)
	if err := fn(&old, s.now); err != nil {
		return err
	}
	s.byID[id] = old
	if s.loseCommitOnce {
		s.loseCommitOnce = false
		return errors.New("fixture commit reply unavailable")
	}
	return nil
}

func supportTest(t *testing.T) (Scope, Scope, *memoryStore, *Service) {
	t.Helper()
	a, err := CheckoutScope("prj_"+strings.Repeat("a", 32), "AAAAAAAAAAAAAAAAAA")
	if err != nil {
		t.Fatal("scope A")
	}
	b, err := CheckoutScope("prj_"+strings.Repeat("b", 32), "BBBBBBBBBBBBBBBBBB")
	if err != nil {
		t.Fatal("scope B")
	}
	store := &memoryStore{now: time.Date(2026, 12, 9, 16, 0, 0, 0, time.UTC), byID: make(map[TicketID]Ticket)}
	s, err := New(store, func(_ context.Context, scope Scope) (PaymentSummary, error) {
		if scope != a && scope != b {
			return PaymentSummary{}, errors.New("upstream internal result")
		}
		return PaymentSummary{Method: "usdt.bep20", Status: Waiting}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return a, b, store, s
}

func keyAt(n int) string {
	var x [16]byte
	x[0], x[1] = byte(n), byte(n>>8)
	return base64.RawURLEncoding.EncodeToString(x[:])
}

func openSupport(t *testing.T, s *Service, scope Scope) Opened {
	t.Helper()
	v, err := s.Open(t.Context(), scope)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestCheckoutTicketScopeAndGuestContinuity(t *testing.T) {
	a, b, store, s := supportTest(t)
	ctx := t.Context()
	one := openSupport(t, s, a)
	second := openSupport(t, s, a)
	other := openSupport(t, s, b)
	if one.ID == second.ID || one.Key == second.Key || one.Key == other.Key || !one.ExpiresAt.Equal(store.now.Add(TicketTTL)) {
		t.Fatal("scope must get independent entropy and fixed expiry")
	}
	token, err := ParseGuestKey(one.Key.Token())
	if err != nil || token != one.Key || strings.Contains(fmt.Sprintf("%+v", one), one.Key.Token()) {
		t.Fatal("cookie round-trip/redaction")
	}
	if _, err = ParseGuestKey(one.Key.Token() + "="); err != ErrAccess {
		t.Fatal("accepted alternate bearer spelling")
	}
	if _, err = s.GuestSend(ctx, a, one.ID, token, keyAt(1), "  вопрос по оплате  "); err != nil {
		t.Fatal(err)
	}
	for _, trial := range []struct {
		scope Scope
		id    TicketID
		key   GuestKey
	}{
		{b, one.ID, token}, {a, one.ID, other.Key}, {a, second.ID, token}, {b, other.ID, token}, {a, one.ID, GuestKey{}},
	} {
		if out, err := s.GuestRead(ctx, trial.scope, trial.id, trial.key, 0); err != ErrAccess || out != nil {
			t.Fatalf("cross-scope or public-link access was not refused: %v", err)
		}
	}
	out, err := s.GuestRead(ctx, a, one.ID, token, 0)
	if err != nil || len(out) != 1 || out[0].Content != "вопрос по оплате" || out[0].Author != Buyer {
		t.Fatal("original ticket was not readable")
	}
	out[0].Content = "test copy must not mutate storage"
	again, err := s.GuestRead(ctx, a, one.ID, token, 0)
	if err != nil || len(again) != 1 || again[0].Content != "вопрос по оплате" {
		t.Fatal("unsafe read alias")
	}
	store.now = one.ExpiresAt
	if _, err = s.GuestRead(ctx, a, one.ID, token, 0); err != ErrAccess {
		t.Fatal("expired bearer accepted")
	}
}

func TestCheckoutTicketExactMsgReplayAndBoundedCapacity(t *testing.T) {
	a, b, store, s := supportTest(t)
	ctx := t.Context()
	one := openSupport(t, s, a)
	for i := 1; i < MaxTicketsPerCheckout; i++ {
		_ = openSupport(t, s, a)
	}
	if _, err := s.Open(ctx, a); err != ErrCapacity {
		t.Fatal("same checkout cap not applied")
	}
	_ = openSupport(t, s, b)
	store.loseCommitOnce = true
	if v, err := s.GuestSend(ctx, a, one.ID, one.Key, keyAt(1), "first"); err != ErrUnavailable || v != (Message{}) {
		t.Fatal("unknown commit exposed a message")
	}
	v, err := s.GuestSend(ctx, a, one.ID, one.Key, keyAt(1), "first")
	if err != nil || v.Sequence != 1 {
		t.Fatal("exact replay duplicated")
	}
	if _, err = s.GuestSend(ctx, a, one.ID, one.Key, keyAt(1), "edited"); err != ErrConflict {
		t.Fatal("alternate intent replaced a message")
	}
	if _, err = s.GuestSend(ctx, a, one.ID, one.Key, keyAt(2), "\x1bcontrol"); err != ErrInvalid {
		t.Fatal("unexpected controls accepted")
	}
	if _, err = s.GuestSend(ctx, a, one.ID, one.Key, keyAt(2), strings.Repeat("ё", 1001)); err != ErrInvalid {
		t.Fatal("oversized UTF-8 accepted")
	}
	for i := 2; i <= MaxMessagesPerTicket; i++ {
		if _, err = s.GuestSend(ctx, a, one.ID, one.Key, keyAt(i), "line"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.GuestSend(ctx, a, one.ID, one.Key, keyAt(100), "line"); err != ErrCapacity {
		t.Fatal("durable bound absent")
	}
	out, err := s.GuestRead(ctx, a, one.ID, one.Key, 1)
	if err != nil || len(out) != MaxReadMessages || out[0].Sequence != 2 || out[len(out)-1].Sequence != MaxReadMessages+1 {
		t.Fatal("page not bounded by sequence")
	}
	if _, err = s.GuestRead(ctx, a, one.ID, one.Key, MaxMessagesPerTicket+1); err != ErrInvalid {
		t.Fatal("invalid cursor")
	}
}

func TestCheckoutTicketStaffAuthAndMinimalInfo(t *testing.T) {
	a, b, _, s := supportTest(t)
	ctx := t.Context()
	one := openSupport(t, s, a)
	other := openSupport(t, s, b)
	permA := func(_ context.Context, scope Scope) error {
		if scope == a {
			return nil
		}
		return errors.New("staff grant missing")
	}
	if _, err := s.StaffInfo(ctx, b, other.ID, permA); err != ErrAccess {
		t.Fatal("cross-tenant info")
	}
	if _, err := s.StaffRead(ctx, b, other.ID, permA, 0); err != ErrAccess {
		t.Fatal("cross-tenant staff conversation")
	}
	if _, err := s.StaffSend(ctx, b, other.ID, permA, keyAt(1), "test"); err != ErrAccess {
		t.Fatal("cross-tenant staff reply")
	}
	checks := 0
	revoked := func(_ context.Context, _ Scope) error {
		checks++
		if checks == 1 {
			return nil
		}
		return ErrAccess
	}
	if _, err := s.StaffSend(ctx, a, one.ID, revoked, keyAt(1), "after revoke"); err != ErrAccess || checks != 2 {
		t.Fatal("revocation was ignored")
	}
	if out, err := s.GuestRead(ctx, a, one.ID, one.Key, 0); err != nil || len(out) != 0 {
		t.Fatal("failed auth wrote conversation")
	}
	if v, err := s.StaffSend(ctx, a, one.ID, permA, keyAt(1), "use the exact checkout"); err != nil || v.Author != Support {
		t.Fatal("authorized staff append")
	}
	status, err := s.StaffInfo(ctx, a, one.ID, permA)
	j, jerr := json.Marshal(status)
	if err != nil || jerr != nil || string(j) != `{"method":"usdt.bep20","status":"waiting"}` {
		t.Fatal("info not limited to allowlisted fields")
	}
}

func TestExactTelegramTopicActorRevocationAndNoFallback(t *testing.T) {
	a, b, _, s := supportTest(t)
	one := openSupport(t, s, a)
	operatorList := []int64{7}
	cfg := TelegramSetup{Project: a.Project(), Mode: TelegramGlobal, Revision: 5, BotID: 17, BotGeneration: 3, ForumChatID: -900, OperatorAllowlist: operatorList}
	p, err := NewTelegramPolicy(cfg)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := p.Bind(a, one.ID, 25)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Bind(b, one.ID, 25); err != ErrAccess {
		t.Fatal("global bot did not scope project")
	}
	g := VerifiedForumMessage{BotID: 17, BotGeneration: 3, ChatID: -900, ThreadID: 25, SenderID: 7, UpdateID: 1, MessageID: 2, IsForumSupergroup: true,
		IsTopicMessage: true, Intent: ForumInfo, Text: "/info"}
	for _, reservedThread := range []int64{0, 1} {
		if _, err = p.Bind(a, one.ID, reservedThread); err != ErrAccess {
			t.Fatal("missing or General topic admitted by Bind")
		}
		directBinding, directMessage := bound, g
		directBinding.ThreadID, directMessage.ThreadID = reservedThread, reservedThread
		directMessage.Intent, directMessage.Text = ForumText, "must not reach a support dialog"
		if _, err := directBinding.Authorize(p, directMessage); err != ErrAccess {
			t.Fatal("missing or General topic admitted by Authorize")
		}
	}
	operatorList[0] = 8
	if out, err := bound.Authorize(p, g); err != ErrAccess || out != (AuthorizedForumMessage{}) {
		t.Fatal("reply permissions cannot read payment context")
	}
	g.Intent, g.Text = ForumText, "one scoped reply"
	if out, err := bound.Authorize(p, g); err != nil || out.Scope != a || out.Ticket != one.ID || out.Intent != ForumText || out.Text != g.Text {
		t.Fatal("genuine scoped reply not admitted")
	}
	for _, bad := range []func(*VerifiedForumMessage){
		func(m *VerifiedForumMessage) { m.ChatID = -901 },
		func(m *VerifiedForumMessage) { m.ThreadID = 26 },
		func(m *VerifiedForumMessage) { m.BotID = 18 },
		func(m *VerifiedForumMessage) { m.BotGeneration = 2 },
		func(m *VerifiedForumMessage) { m.SenderID = 8 },
		func(m *VerifiedForumMessage) { m.IsForumSupergroup = false },
		func(m *VerifiedForumMessage) { m.IsTopicMessage = false },
		func(m *VerifiedForumMessage) { m.IsBot = true },
		func(m *VerifiedForumMessage) { m.HasSenderChat = true },
		func(m *VerifiedForumMessage) { m.IsForwarded = true },
		func(m *VerifiedForumMessage) { m.UpdateID = 0 },
	} {
		m := g
		bad(&m)
		if _, err := bound.Authorize(p, m); err != ErrAccess {
			t.Fatal("forum mismatch admitted")
		}
	}
	for _, q := range []TelegramSetup{
		{Project: a.Project(), Mode: TelegramOff, Revision: 6},
		{Project: a.Project(), Mode: TelegramGlobal, Revision: 6, BotID: 17, BotGeneration: 3, ForumChatID: -900, OperatorAllowlist: []int64{7}},
		{Project: a.Project(), Mode: TelegramDedicated, Revision: 5, BotID: 17, BotGeneration: 3, ForumChatID: -900, StoreAllowlist: []int64{7}},
	} {
		newer, err := NewTelegramPolicy(q)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = bound.Authorize(newer, g); err != ErrAccess {
			t.Fatal("changed settings retroactively admitted stale binding")
		}
	}
	g.Intent, g.Text = ForumText, "  plain UTF-8  "
	if out, err := bound.Authorize(p, g); err != nil || out.Text != "plain UTF-8" {
		t.Fatal("exact topic plain reply unavailable")
	}
	g.Intent, g.Text = ForumText, "/paid"
	if _, err := bound.Authorize(p, g); err != ErrInvalid {
		t.Fatal("unrecognized operator command accepted")
	}
}

// A global bot may use one operator-only forum for multiple projects, but
// General is never a ticket and an accepted topic never retargets to a
// different project, operator allowlist, or bot generation.
func TestTelegramSharedForumBindsOnlyNonGeneralTicketTopics(t *testing.T) {
	a, b, _, s := supportTest(t)
	one, other := openSupport(t, s, a), openSupport(t, s, b)
	c := TelegramSetup{Project: a.Project(), Mode: TelegramGlobal, Revision: 5, BotID: 17, BotGeneration: 3,
		ForumChatID: -900, OperatorAllowlist: []int64{7}}
	p, err := NewTelegramPolicy(c)
	if err != nil {
		t.Fatal(err)
	}
	c.Project, c.OperatorAllowlist = b.Project(), []int64{8}
	q, err := NewTelegramPolicy(c)
	if err != nil {
		t.Fatal(err)
	}
	at, err := p.Bind(a, one.ID, 2)
	if err != nil {
		t.Fatal("smallest non-General topic refused")
	}
	bt, err := q.Bind(b, other.ID, maxTelegramThreadID)
	if err != nil {
		t.Fatal("largest valid topic refused")
	}
	for _, thread := range []int64{0, 1, maxTelegramThreadID + 1} {
		if bad, err := p.Bind(a, one.ID, thread); err != ErrAccess || bad != (TopicBinding{}) {
			t.Fatalf("invalid topic %d admitted", thread)
		}
	}
	ev := VerifiedForumMessage{BotID: 17, BotGeneration: 3, ChatID: at.ChatID, ThreadID: at.ThreadID,
		SenderID: 7, UpdateID: 1, MessageID: 2, IsForumSupergroup: true, IsTopicMessage: true, Intent: ForumText, Text: "scoped reply"}
	if got, err := at.Authorize(p, ev); err != nil || got.Scope != a || got.Ticket != one.ID || got.Text != "scoped reply" {
		t.Fatal("project A exact route refused")
	}
	forgedGeneral, gen := at, ev
	forgedGeneral.ThreadID, gen.ThreadID = 1, 1
	if got, err := forgedGeneral.Authorize(p, gen); err != ErrAccess || got != (AuthorizedForumMessage{}) {
		t.Fatal("General authorize fallback")
	}
	if got, err := at.Authorize(q, ev); err != ErrAccess || got != (AuthorizedForumMessage{}) {
		t.Fatal("project B policy admitted A binding")
	}
	ev.ThreadID = bt.ThreadID
	if got, err := bt.Authorize(q, ev); err != ErrAccess || got != (AuthorizedForumMessage{}) {
		t.Fatal("A operator admitted to B in shared forum")
	}
	ev.SenderID = 8
	if got, err := bt.Authorize(q, ev); err != nil || got.Scope != b || got.Ticket != other.ID {
		t.Fatal("project B exact route refused")
	}
	c.BotGeneration++
	rotated, err := NewTelegramPolicy(c)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := bt.Authorize(rotated, ev); err != ErrAccess || got != (AuthorizedForumMessage{}) {
		t.Fatal("old topic authorized under rotated bot generation")
	}
}
