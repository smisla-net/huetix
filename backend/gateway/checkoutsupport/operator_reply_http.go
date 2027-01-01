package checkoutsupport

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	operatorReplyPrefix   = "/api/admin/projects/"
	operatorReplyPivot    = "/checkout-support/"
	operatorReplySuffix   = "/reply"
	OperatorReplyRoute    = operatorReplyPrefix + ":project_id" + operatorReplyPivot + ":trade_id" + operatorReplySuffix
	OperatorReplyTicket   = "X-Huetix-Checkout-Support-Ticket"
	operatorReplyDeadline = 5 * time.Second
)

// OperatorReplyHTTPConfig is supplied by the installation owner router, not
// from request data. Authorize must verify the current owner session, CSRF
// and ownership of exactly scope.Project(). A merchant credential is not an
// operator credential. Without admitted router proof, require physical TLS.
type OperatorReplyHTTPConfig struct {
	Origin          string
	Authorize       func(*http.Request, Scope) error
	IngressAdmitted func(*http.Request) bool
}

type operatorReplyHTTP struct {
	service         *Service
	origin, host    string
	authorize       func(*http.Request, Scope) error
	ingressAdmitted func(*http.Request) bool
	slots           chan struct{}
}

// NewOperatorReplyHTTP is dormant. It does not create tickets, configure staff
// users, discover a ticket, log messages or return their contents to the owner.
func NewOperatorReplyHTTP(s *Service, c OperatorReplyHTTPConfig) (http.Handler, error) {
	u, err := url.Parse(c.Origin)
	if s == nil || c.Authorize == nil || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil ||
		u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || u.Opaque != "" ||
		u.String() != c.Origin || !validSupportAuthority(u) {
		return nil, ErrInvalid
	}
	return &operatorReplyHTTP{service: s, origin: c.Origin, host: u.Host, authorize: c.Authorize,
		ingressAdmitted: c.IngressAdmitted, slots: make(chan struct{}, 2)}, nil
}

func operatorReplyScope(path string) (Scope, error) {
	if !strings.HasPrefix(path, operatorReplyPrefix) || !strings.HasSuffix(path, operatorReplySuffix) {
		return Scope{}, ErrAccess
	}
	scope := strings.TrimSuffix(strings.TrimPrefix(path, operatorReplyPrefix), operatorReplySuffix)
	project, trade, ok := strings.Cut(scope, operatorReplyPivot)
	if !ok {
		return Scope{}, ErrAccess
	}
	return CheckoutScope(project, trade)
}

func (h *operatorReplyHTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	notFound := func() { w.WriteHeader(http.StatusNotFound) }
	if r == nil || r.URL == nil || r.Method != http.MethodPost || r.Host != h.host ||
		r.URL.Host != "" || r.URL.Scheme != "" || r.URL.Opaque != "" || r.URL.RawPath != "" ||
		r.URL.Fragment != "" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.RequestURI != r.URL.Path ||
		len(r.TransferEncoding) != 0 {
		notFound()
		return
	}
	transport := r.TLS != nil
	if h.ingressAdmitted != nil {
		transport = h.ingressAdmitted(r)
	}
	origin, site := r.Header.Values("Origin"), r.Header.Values("Sec-Fetch-Site")
	if !transport || len(origin) != 1 || origin[0] != h.origin || len(site) != 1 || site[0] != "same-origin" {
		notFound()
		return
	}
	scope, err := operatorReplyScope(r.URL.Path)
	tickets := r.Header.Values(OperatorReplyTicket)
	if err != nil || len(tickets) != 1 {
		notFound()
		return
	}
	ticket, err := ParseTicketID(tickets[0])
	if err != nil {
		notFound()
		return
	}

	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		notFound()
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operatorReplyDeadline)
	defer cancel()
	check := func(ctx context.Context, actual Scope) error {
		if actual != scope || ctx.Err() != nil {
			return ErrAccess
		}
		return h.authorize(r.WithContext(ctx), scope)
	}
	if check(ctx, scope) != nil {
		notFound()
		return
	}
	// Project ownership cannot substitute for proof of the saved invoice.
	// Consult the same immutable BSC USDT order evidence as the buyer lane.
	payment, err := h.service.checkout(ctx, scope)
	if err != nil || !payment.valid() || payment.Method != "usdt.bep20" {
		notFound()
		return
	}
	key, text, ok := parseSupportMessage(w, r)
	if !ok {
		supportError(w, ErrInvalid)
		return
	}
	if _, err := h.service.StaffSend(ctx, scope, ticket, check, key, text); err != nil {
		if err == ErrAccess {
			notFound()
			return
		}
		supportError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
