package checkoutsupport

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	operatorInboxPrefix     = "/api/admin/projects/"
	operatorInboxPath       = "/checkout-support/inbox"
	operatorTranscriptPath  = "/transcript"
	operatorSupportPivot    = "/checkout-support/"
	OperatorInboxRoute      = operatorInboxPrefix + ":project_id" + operatorInboxPath
	OperatorTranscriptRoute = operatorInboxPrefix + ":project_id" + operatorSupportPivot + ":trade_id" + operatorTranscriptPath

	OperatorInboxProjection  = "X-Huetix-Checkout-Support-Inbox-Projection"
	OperatorInboxLifecycleV3 = "lifecycle-v3"
	OperatorInboxBefore      = "X-Huetix-Checkout-Support-Before"
	OperatorTranscriptAfter  = "X-Huetix-Checkout-Support-After"
	OperatorTranscriptTicket = "X-Huetix-Checkout-Support-Ticket"
)

// OperatorInboxHTTPConfig may be constructed only with the installation's
// current owner-session, CSRF and exact project-ownership verifier.
type OperatorInboxHTTPConfig struct {
	Origin          string
	Authorize       func(*http.Request, string) error
	IngressAdmitted func(*http.Request) bool
}

type operatorInboxHTTP struct {
	service         *Service
	store           operatorInboxStore
	origin, host    string
	authorize       func(*http.Request, string) error
	ingressAdmitted func(*http.Request) bool
	slots           chan struct{}
}

// NewOperatorInboxHTTP does not mount routes or enable support. The existing
// inbox and transcript POSTs remain read-only. A separately selected v3 store
// permits the lifecycle resource under the same owner POST envelope.
func NewOperatorInboxHTTP(s *Service, cfg OperatorInboxHTTPConfig) (http.Handler, error) {
	u, err := url.Parse(cfg.Origin)
	if s == nil || cfg.Authorize == nil || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil ||
		u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || u.Opaque != "" ||
		u.String() != cfg.Origin || !validSupportAuthority(u) {
		return nil, ErrInvalid
	}
	store, ok := s.store.(operatorInboxStore)
	if !ok {
		return nil, ErrUnavailable
	}
	return &operatorInboxHTTP{service: s, store: store, origin: cfg.Origin, host: u.Host, authorize: cfg.Authorize,
		ingressAdmitted: cfg.IngressAdmitted, slots: make(chan struct{}, 2)}, nil
}

func (h *operatorInboxHTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	notFound := func() { w.WriteHeader(http.StatusNotFound) }
	if r == nil || r.URL == nil || r.Method != http.MethodPost || r.Host != h.host || r.ContentLength != 0 ||
		r.URL.Host != "" || r.URL.Scheme != "" || r.URL.Opaque != "" || r.URL.RawPath != "" ||
		r.URL.Fragment != "" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.RequestURI != r.URL.Path ||
		len(r.TransferEncoding) != 0 || !strings.HasPrefix(r.URL.Path, operatorInboxPrefix) {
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
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	target := strings.TrimPrefix(r.URL.Path, operatorInboxPrefix)
	if project, ok := strings.CutSuffix(target, operatorInboxPath); ok {
		h.list(ctx, w, r, project)
		return
	}
	if len(r.Header.Values(OperatorInboxProjection)) != 0 {
		notFound()
		return
	}
	project, rest, ok := strings.Cut(target, operatorSupportPivot)
	if trade, matches := strings.CutSuffix(rest, operatorLifecyclePath); ok && matches && h.service.lifecycleEnabled() {
		h.lifecycleV1(ctx, w, r, project, trade)
		return
	}
	trade, finish := strings.CutSuffix(rest, operatorTranscriptPath)
	if !ok || !finish {
		notFound()
		return
	}
	h.transcript(ctx, w, r, project, trade)
}

func (h *operatorInboxHTTP) list(ctx context.Context, w http.ResponseWriter, r *http.Request, project string) {
	beforeHeader := r.Header.Values(OperatorInboxBefore)
	if !projectPattern.MatchString(project) || len(beforeHeader) > 1 ||
		len(r.Header.Values(OperatorTranscriptTicket)) != 0 || len(r.Header.Values(OperatorTranscriptAfter)) != 0 {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	before, err := parseOperatorInboxCursor(r.Header.Get(OperatorInboxBefore))
	check := func(ctx context.Context, actual string) error {
		if actual != project || ctx.Err() != nil {
			return ErrAccess
		}
		return h.authorize(r.WithContext(ctx), project)
	}
	if err != nil || check(ctx, project) != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	projection := r.Header.Values(OperatorInboxProjection)
	var page operatorInboxPage
	if len(projection) == 0 {
		page, err = h.store.operatorInbox(ctx, project, before, check)
	} else {
		store, ok := h.store.(operatorLifecycleInboxStore)
		if len(projection) != 1 || projection[0] != OperatorInboxLifecycleV3 || !ok || !h.service.lifecycleEnabled() {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		page, err = store.operatorLifecycleInbox(ctx, project, before, check)
	}
	if err != nil {
		operatorInboxError(w, err)
		return
	}
	supportJSON(w, http.StatusOK, page)
}

func parseOperatorTranscriptAfter(raw string) (uint64, bool) {
	if raw == "" {
		return 0, true
	}
	if len(raw) > 2 {
		return 0, false
	}
	n, err := strconv.ParseUint(raw, 10, 8)
	return n, err == nil && n <= MaxMessagesPerTicket && strconv.FormatUint(n, 10) == raw
}

func (h *operatorInboxHTTP) transcript(ctx context.Context, w http.ResponseWriter, r *http.Request, project, trade string) {
	tickets := r.Header.Values(OperatorTranscriptTicket)
	if len(tickets) != 1 || len(r.Header.Values(OperatorTranscriptAfter)) > 1 || len(r.Header.Values(OperatorInboxBefore)) != 0 {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	scope, scopeErr := CheckoutScope(project, trade)
	ticket, ticketErr := ParseTicketID(tickets[0])
	after, afterOK := parseOperatorTranscriptAfter(r.Header.Get(OperatorTranscriptAfter))
	check := func(ctx context.Context, actual Scope) error {
		if actual != scope || ctx.Err() != nil {
			return ErrAccess
		}
		return h.authorize(r.WithContext(ctx), scope.Project())
	}
	if scopeErr != nil || ticketErr != nil || !afterOK || check(ctx, scope) != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	// An authorized project does not substitute for the exact saved
	// checkout. The qualification summary is not returned in the transcript.
	payment, err := h.service.checkout(ctx, scope)
	if err != nil || !payment.valid() || payment.Method != "usdt.bep20" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	messages, err := h.service.StaffRead(ctx, scope, ticket, check, after)
	if err != nil {
		operatorInboxError(w, err)
		return
	}
	out := make([]supportMessage, 0, len(messages))
	for _, m := range messages {
		out = append(out, projectSupportMessage(m))
	}
	supportJSON(w, http.StatusOK, struct {
		Messages []supportMessage `json:"messages"`
	}{out})
}

func operatorInboxError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrAccess) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	supportError(w, ErrUnavailable)
}
