package checkoutsupport

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	operatorStatusPath  = "/checkout-support/status"
	OperatorStatusRoute = operatorInboxPrefix + ":project_id" + operatorStatusPath
)

type operatorStatusHTTP struct {
	origin, host string
	authorize    func(*http.Request, string) error
	admitted     func(*http.Request) bool
	webPolicy    func(context.Context, string) (bool, error)
	lifecycle    bool
	slot         chan struct{}
}

type operatorSupportStatus struct {
	CheckoutWeb   string `json:"checkout_web"`
	TelegramRelay string `json:"telegram_relay"`
}

// NewOperatorStatusHTTP is a read-only owner view that can exist even while
// all actual chat routes are off. A nil webPolicy means the web profile is
// not selected. This stock composition has no Telegram sender or delivery
// receipts. Its response cannot assert that any notification failed or sent.
func NewOperatorStatusHTTP(cfg OperatorInboxHTTPConfig, webPolicy func(context.Context, string) (bool, error), lifecycle ...bool) (http.Handler, error) {
	u, err := url.Parse(cfg.Origin)
	// Match the ordinary owner host admission rather than adding a new
	// public-host requirement to existing OFF self-host installations.
	if len(lifecycle) > 1 || cfg.Authorize == nil || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil ||
		cfg.Origin != "https://"+u.Host || strings.ToLower(u.Host) != u.Host {
		return nil, ErrInvalid
	}
	return &operatorStatusHTTP{origin: cfg.Origin, host: u.Host, authorize: cfg.Authorize,
		admitted: cfg.IngressAdmitted, webPolicy: webPolicy, lifecycle: len(lifecycle) == 1 && lifecycle[0], slot: make(chan struct{}, 1)}, nil
}

func (h *operatorStatusHTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	notFound := func() { w.WriteHeader(http.StatusNotFound) }
	if r == nil || r.URL == nil || r.Method != http.MethodGet || r.Host != h.host || r.ContentLength != 0 ||
		r.URL.Host != "" || r.URL.Scheme != "" || r.URL.Opaque != "" || r.URL.RawPath != "" ||
		r.URL.Fragment != "" || r.URL.RawQuery != "" || r.URL.ForceQuery || r.RequestURI != r.URL.Path ||
		len(r.TransferEncoding) != 0 || !strings.HasPrefix(r.URL.Path, operatorInboxPrefix) {
		notFound()
		return
	}
	transport := r.TLS != nil
	if h.admitted != nil {
		transport = h.admitted(r)
	}
	origins, sites := r.Header.Values("Origin"), r.Header.Values("Sec-Fetch-Site")
	if !transport || len(origins) > 1 || len(origins) == 1 && origins[0] != h.origin ||
		len(sites) > 1 || len(sites) == 1 && sites[0] != "same-origin" {
		notFound()
		return
	}
	project, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, operatorInboxPrefix), operatorStatusPath)
	if !ok || !projectPattern.MatchString(project) {
		notFound()
		return
	}
	select {
	case h.slot <- struct{}{}:
		defer func() { <-h.slot }()
	default:
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 1500*time.Millisecond)
	defer cancel()
	bound := r.WithContext(ctx)
	authorize := func() bool {
		err := h.authorize(bound, project)
		if ctx.Err() != nil || errors.Is(err, ErrUnavailable) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return false
		}
		if err != nil {
			notFound()
			return false
		}
		return true
	}
	if !authorize() {
		return
	}
	mode := "installation_off"
	if h.webPolicy != nil {
		enabled, err := h.webPolicy(ctx, project)
		if ctx.Err() != nil || err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		// Same live owner/session check after the bounded policy read.
		if !authorize() {
			return
		}
		mode = "project_off"
		if enabled {
			mode = "enabled"
		}
	}
	if mode == "enabled" && h.lifecycle {
		w.Header().Set("X-Huetix-Checkout-Support-Lifecycle", "v3")
	}
	supportJSON(w, http.StatusOK, operatorSupportStatus{CheckoutWeb: mode, TelegramRelay: "not_connected"})
}
