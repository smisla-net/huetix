package checkoutsupport

import (
	"context"
	"errors"
	"net/http"
	"strconv"
)

// New, separately admitted resources only; v1 inbox and transcript clients
// reject unrecognized fields. Neither resource changes those replies.
const (
	operatorLifecyclePath  = "/lifecycle-v1"
	OperatorLifecycleRoute = operatorInboxPrefix + ":project_id" + operatorSupportPivot + ":trade_id" + operatorLifecyclePath
	GuestLifecyclePath     = "support/lifecycle-v1"
	GuestLifecycleRoute    = supportPathPrefix + ":trade_id/" + GuestLifecyclePath
	LifecycleAction        = "X-Huetix-Checkout-Support-Action"
	LifecycleRevision      = "X-Huetix-Checkout-Support-Revision"
	LifecycleLastSeq       = "X-Huetix-Checkout-Support-Last-Seq"
	maxLifecycleRevision   = 2147483646 // even: always leave room to reopen
)

type lifecycleView struct {
	Closed   bool `json:"closed"`
	Revision int  `json:"revision"`
	LastSeq  int  `json:"last_seq"`
	Waiting  bool `json:"waiting"`
}

type lifecycleCommand struct {
	action            string
	revision, lastSeq int
}

type lifecycleStore interface {
	ticketLifecycle(context.Context, Scope, TicketID, StaffAuthorization, GuestKey, lifecycleCommand) (lifecycleView, error)
}

var _ lifecycleStore = (*PostgresStore)(nil)

func lifecycleNumber(values []string) (int, bool) {
	if len(values) != 1 || len(values[0]) > 10 {
		return 0, false
	}
	v, err := strconv.ParseUint(values[0], 10, 31)
	return int(v), err == nil && strconv.FormatUint(v, 10) == values[0]
}

func (c lifecycleCommand) valid() bool {
	switch c.action {
	case "inspect":
		return c.revision == 0 && c.lastSeq == 0
	case "close", "reopen":
		return c.revision >= 0 && c.revision < maxLifecycleRevision &&
			c.lastSeq > 0 && c.lastSeq <= MaxMessagesPerTicket
	default:
		return false
	}
}

func parseLifecycleCommand(h http.Header) (lifecycleCommand, bool) {
	actions, revisions, last := h.Values(LifecycleAction), h.Values(LifecycleRevision), h.Values(LifecycleLastSeq)
	if len(actions) != 1 || len(h.Values(OperatorInboxBefore)) != 0 || len(h.Values(OperatorTranscriptAfter)) != 0 {
		return lifecycleCommand{}, false
	}
	c := lifecycleCommand{action: actions[0]}
	if c.action == "inspect" {
		return c, len(revisions) == 0 && len(last) == 0
	}
	var revOK, seqOK bool
	c.revision, revOK = lifecycleNumber(revisions)
	c.lastSeq, seqOK = lifecycleNumber(last)
	return c, revOK && seqOK && c.valid()
}

// The latest event stores the exact last sequence observed when it committed.
// A repeated close/reopen reads back only that exact transition while current.
// A newer message, a newer decision, and a no-op all require a fresh inspect.
func planLifecycle(c lifecycleCommand, revision, eventSeq, last int, author Author) (lifecycleView, bool, error) {
	if !c.valid() {
		return lifecycleView{}, false, ErrAccess
	}
	closed := revision%2 == 1
	if revision < 0 || revision > maxLifecycleRevision || eventSeq < 0 || eventSeq > last ||
		eventSeq >= MaxMessagesPerTicket || (revision == 0) != (eventSeq == 0) ||
		closed && eventSeq != last || last < 0 || last > MaxMessagesPerTicket ||
		last == 0 && author != "" || last > 0 && author != Buyer && author != Support {
		return lifecycleView{}, false, ErrUnavailable
	}
	view := lifecycleView{Closed: closed, Revision: revision, LastSeq: last, Waiting: !closed && author == Buyer}
	if c.action == "inspect" {
		return view, false, nil
	}
	if last == 0 || last >= MaxMessagesPerTicket || last != c.lastSeq {
		return lifecycleView{}, false, ErrConflict
	}
	wantClosed := c.action == "close"
	if revision == c.revision+1 && closed == wantClosed && eventSeq == c.lastSeq {
		return view, false, nil
	}
	if c.revision != revision || closed == wantClosed {
		return lifecycleView{}, false, ErrConflict
	}
	view.Revision++
	view.Closed = wantClosed
	view.Waiting = !wantClosed && author == Buyer
	return view, true, nil
}

// Called only after the ordinary owner inbox POST envelope admits its
// canonical path, empty body, exact ingress, same-origin checks and budget.
func (h *operatorInboxHTTP) lifecycleV1(ctx context.Context, w http.ResponseWriter, r *http.Request, project, trade string) {
	tickets := r.Header.Values(OperatorTranscriptTicket)
	scope, err := CheckoutScope(project, trade)
	c, ok := parseLifecycleCommand(r.Header)
	if err != nil || !ok || len(tickets) != 1 {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	ticket, err := ParseTicketID(tickets[0])
	check := func(ctx context.Context, actual Scope) error {
		if ctx.Err() != nil || actual != scope {
			return ErrAccess
		}
		return h.authorize(r.WithContext(ctx), scope.Project())
	}
	store, supported := h.service.store.(lifecycleStore)
	if err != nil || !supported || check(ctx, scope) != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	// Only the same saved legacy BSC/USDT checkout as transcript and reply.
	payment, err := h.service.checkout(ctx, scope)
	if err != nil || !payment.valid() || payment.Method != "usdt.bep20" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	view, err := store.ticketLifecycle(ctx, scope, ticket, check, GuestKey{}, c)
	if errors.Is(err, ErrConflict) {
		supportJSON(w, http.StatusConflict, struct {
			Code string `json:"code"`
		}{"support_lifecycle_conflict"})
		return
	}
	if err != nil {
		operatorInboxError(w, err)
		return
	}
	supportJSON(w, http.StatusOK, view)
}

// Called only after guestHTTP enforces the checkout origin, saved order,
// quota, single path-scoped cookie, empty body and canonical GET target.
func (h *guestHTTP) lifecycleV1(ctx context.Context, w http.ResponseWriter, r *http.Request, scope Scope, ticket TicketID, guest GuestKey) {
	for _, name := range []string{LifecycleAction, LifecycleRevision, LifecycleLastSeq, OperatorTranscriptTicket, OperatorInboxBefore, OperatorTranscriptAfter} {
		if len(r.Header.Values(name)) != 0 {
			supportError(w, ErrAccess)
			return
		}
	}
	store, ok := h.s.store.(lifecycleStore)
	if !ok || r.Method != http.MethodGet || guest == (GuestKey{}) {
		supportError(w, ErrAccess)
		return
	}
	view, err := store.ticketLifecycle(ctx, scope, ticket, nil, guest, lifecycleCommand{action: "inspect"})
	if err != nil {
		supportError(w, err)
		return
	}
	supportJSON(w, http.StatusOK, struct {
		Closed bool `json:"closed"`
	}{view.Closed})
}
