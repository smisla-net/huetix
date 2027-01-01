package checkoutsupport

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	GuestReadReceiptSuffix   = "support/read"
	GuestReadReceiptRoute    = supportPathPrefix + ":trade_id/" + GuestReadReceiptSuffix
	operatorReadReceiptPath  = "/read"
	OperatorReadReceiptRoute = operatorInboxPrefix + ":project_id" + operatorSupportPivot + ":trade_id" + operatorReadReceiptPath
	ReadReceiptHeader        = "X-Huetix-Checkout-Support-Read"
)

type readReceipt struct {
	Seq    uint64    `json:"seq"`
	ReadAt time.Time `json:"read_at"`
}

// The party allowed to mark each sequence is determined exclusively by
// its saved author, never by a request field. Visibility can be disjoint:
// acknowledging 2 and 5 does not acknowledge 1, 3, 4 or any future row.
type receiptAccess struct {
	scope    Scope
	id       TicketID
	incoming Author
	proof    guestReadChallenge
	check    func(context.Context, []byte) error
}

type receiptStore interface {
	readReceipts(context.Context, receiptAccess, []uint64) ([]readReceipt, error)
}

type readReceiptHTTP struct {
	host, origin string
	ingress      func(*http.Request) bool
	slots        chan struct{}
	bind         func(context.Context, *http.Request) (receiptAccess, error)
	store        receiptStore
}

// NewReadReceiptHTTP is the independent operator adapter. A standalone
// guest adapter is never issued; use the explicitly admitted guest pair.
func NewReadReceiptHTTP(base http.Handler) (http.Handler, error) {
	if _, ok := base.(*operatorInboxHTTP); !ok {
		return nil, ErrUnavailable
	}
	return newReadReceiptHTTP(base)
}

func newReadReceiptHTTP(base http.Handler) (http.Handler, error) {
	var h readReceiptHTTP
	var service *Service
	switch v := base.(type) {
	case *guestHTTP:
		if v == nil {
			return nil, ErrUnavailable
		}
		h.host, h.origin, h.ingress = v.authority, v.origin, v.ingressAdmitted
		h.slots, h.bind, service = v.localLimit, v.bindReadReceipts, v.s
	case *operatorInboxHTTP:
		if v == nil {
			return nil, ErrUnavailable
		}
		h.host, h.origin, h.ingress = v.host, v.origin, v.ingressAdmitted
		h.slots, h.bind, service = v.slots, v.bindReadReceipts, v.service
	default:
		return nil, ErrUnavailable
	}
	if service == nil || h.host == "" || h.origin == "" || h.slots == nil {
		return nil, ErrUnavailable
	}
	var ok bool
	h.store, ok = service.store.(receiptStore)
	if !ok {
		return nil, ErrUnavailable
	}
	return &h, nil
}

// GET is an observation only. POST must carry exactly one nonempty,
// ascending list of canonical input sequence numbers. No wildcard,
// through-cursor, client clock, or implicit "mark all" is accepted.
func receiptSequences(method string, values []string) ([]uint64, bool) {
	if method == http.MethodGet {
		return nil, len(values) == 0
	}
	if method != http.MethodPost || len(values) != 1 || len(values[0]) > 3*MaxMessagesPerTicket-1 {
		return nil, false
	}
	var seqs []uint64
	var last uint64
	for _, part := range strings.Split(values[0], ",") {
		n, err := strconv.ParseUint(part, 10, 8)
		if err != nil || n <= last || n > MaxMessagesPerTicket || strconv.FormatUint(n, 10) != part {
			return nil, false
		}
		seqs = append(seqs, n)
		last = n
	}
	return seqs, len(seqs) > 0
}

func (h *readReceiptHTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	deny := func() { w.WriteHeader(http.StatusNotFound) }
	if r == nil || r.URL == nil || r.Host != h.host || r.ContentLength != 0 || len(r.TransferEncoding) != 0 ||
		r.URL.Host != "" || r.URL.Scheme != "" || r.URL.Opaque != "" || r.URL.RawPath != "" ||
		r.URL.Fragment != "" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.RequestURI != r.URL.Path ||
		len(r.Header.Values(OperatorInboxBefore)) != 0 || len(r.Header.Values(OperatorTranscriptAfter)) != 0 {
		deny()
		return
	}
	transport := r.TLS != nil
	if h.ingress != nil {
		transport = h.ingress(r)
	}
	origin, site := r.Header.Values("Origin"), r.Header.Values("Sec-Fetch-Site")
	visible, ok := receiptSequences(r.Method, r.Header.Values(ReadReceiptHeader))
	if !ok || !transport || len(site) != 1 || site[0] != "same-origin" ||
		len(origin) > 1 || len(origin) == 1 && origin[0] != h.origin || r.Method == http.MethodPost && len(origin) != 1 {
		deny()
		return
	}
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	access, err := h.bind(ctx, r)
	var receipts []readReceipt
	if err == nil {
		receipts, err = h.store.readReceipts(ctx, access, visible)
	}
	switch {
	case errors.Is(err, ErrAccess):
		deny()
	case errors.Is(err, ErrCapacity):
		w.WriteHeader(http.StatusTooManyRequests)
	case err != nil || ctx.Err() != nil || receipts == nil:
		w.WriteHeader(http.StatusServiceUnavailable)
	default:
		supportJSON(w, http.StatusOK, struct {
			Receipts []readReceipt `json:"receipts"`
		}{receipts})
	}
}

func (h *guestHTTP) bindReadReceipts(ctx context.Context, r *http.Request) (receiptAccess, error) {
	var zero receiptAccess
	path, ok := strings.CutPrefix(r.URL.Path, supportPathPrefix)
	trade, exact := strings.CutSuffix(path, "/"+GuestReadReceiptSuffix)
	cookies := r.CookiesNamed(supportCookieName)
	if !ok || !exact || !tradePattern.MatchString(trade) || len(cookies) != 1 ||
		len(r.Header.Values(OperatorTranscriptTicket)) != 0 {
		return zero, ErrAccess
	}
	a, b, found := strings.Cut(cookies[0].Value, ".")
	id, idErr := ParseTicketID(a)
	key, keyErr := ParseGuestKey(b)
	if !found || idErr != nil || keyErr != nil {
		return zero, ErrAccess
	}
	scope, err := h.resolve(ctx, trade)
	if err != nil || !scope.valid() || scope.Trade() != trade {
		if scope == (Scope{}) && (err == ErrCapacity || err == ErrUnavailable) {
			return zero, err
		}
		return zero, ErrAccess
	}
	if err = h.admit(ctx, scope); err != nil {
		return zero, err
	}
	binding, err := bindGuestRead(h.origin, scope, id, key)
	if err != nil {
		return zero, ErrAccess
	}
	proof, err := binding.challenge(r.Header.Values(GuestReadProofHeader))
	if err != nil {
		return zero, ErrAccess
	}
	digest := key.digest()
	return receiptAccess{scope: scope, id: id, incoming: Support, proof: proof, check: func(ctx context.Context, stored []byte) error {
		if ctx.Err() != nil || subtle.ConstantTimeCompare(stored, digest[:]) != 1 {
			return ErrAccess
		}
		return nil
	}}, nil
}

func (h *operatorInboxHTTP) bindReadReceipts(ctx context.Context, r *http.Request) (receiptAccess, error) {
	var zero receiptAccess
	path, ok := strings.CutPrefix(r.URL.Path, operatorInboxPrefix)
	project, rest, pivot := strings.Cut(path, operatorSupportPivot)
	trade, exact := strings.CutSuffix(rest, operatorReadReceiptPath)
	tickets := r.Header.Values(OperatorTranscriptTicket)
	scope, err := CheckoutScope(project, trade)
	if !ok || !pivot || !exact || len(tickets) != 1 || err != nil || len(r.Header.Values(GuestReadProofHeader)) != 0 {
		return zero, ErrAccess
	}
	id, err := ParseTicketID(tickets[0])
	check := func(ctx context.Context, _ []byte) error {
		if ctx.Err() != nil || h.authorize(r.WithContext(ctx), scope.Project()) != nil {
			return ErrAccess
		}
		return nil
	}
	if err != nil || check(ctx, nil) != nil {
		return zero, ErrAccess
	}
	payment, err := h.service.checkout(ctx, scope)
	if err != nil || !payment.valid() || payment.Method != "usdt.bep20" {
		return zero, ErrAccess
	}
	return receiptAccess{scope: scope, id: id, incoming: Buyer, check: check}, nil
}
