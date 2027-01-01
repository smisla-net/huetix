package checkoutsignal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// SignalPath is reserved here for the unmounted first-display prototype.
const SignalPath = "/api/v1/pay/checkout-ready"

const (
	maxSignalBody = 256
	signalBudget  = 250 * time.Millisecond
)

var errSignalHandler = errors.New("checkout signal prototype unavailable")

// ServerAdmission supplies current, bounded, local server snapshots. Neither
// function may open a database connection, perform remote I/O or return
// guessed/stale eligibility. Unknown state is unavailable, not a default ON.
// Invoice is queried only after authenticating the exact supplied trade.
type ServerAdmission struct {
	Installation func(context.Context) (CollectionPolicy, bool)
	Invoice      func(context.Context, string) (Invoice, bool)
}

// FirstWrite contains only the authenticated existing invoice reference and
// server permit constraints. The adapter derives the project from TradeID.
type FirstWrite struct {
	TradeID string
	AuthenticatedPermit
}

// FirstWriter must respect the supplied deadline. A future implementation
// must atomically recheck exact project/invoice, both current policy flags
// and epochs, eligibility and expiry, then deduplicate by original invoice.
// The handler treats every result, including an unknown commit, identically.
type FirstWriter func(context.Context, FirstWrite) error

// BodyReadBudget is a trusted serving-layer operation, not request metadata.
// Before returning nil it must know the current enforced, unexpired absolute
// body read deadline and keep or clamp it to no later than ceiling. It must
// never extend or remove that deadline, including if another bound applies.
// An unknown, expired or unadmittable bound returns an error. The operation
// must not read the body, write a response or wait for network or storage.
type BodyReadBudget func(w http.ResponseWriter, ceiling time.Time) error

// SignalHandler is a non-wired prototype. It does not mutate a stock route,
// consult a database itself, or count anything without a supplied adapter.
type SignalHandler struct {
	permits    *Permits
	admission  ServerAdmission
	bodyBudget BodyReadBudget
	write      FirstWriter
	clock      func() time.Time
	slot       chan struct{}
}

func NewSignalHandler(permits *Permits, admission ServerAdmission, bodyBudget BodyReadBudget, write FirstWriter) (*SignalHandler, error) {
	if permits == nil || permits.tag == nil || permits.ingressMatches == nil ||
		admission.Installation == nil || admission.Invoice == nil || bodyBudget == nil || write == nil {
		return nil, errSignalHandler
	}
	return &SignalHandler{
		permits: permits, admission: admission, bodyBudget: bodyBudget, write: write,
		clock: time.Now, slot: make(chan struct{}, 1),
	}, nil
}

func (h *SignalHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	defer w.WriteHeader(http.StatusNoContent)

	if h == nil || h.permits == nil || h.bodyBudget == nil || !h.admits(r) {
		return
	}
	select {
	case h.slot <- struct{}{}:
		defer func() { <-h.slot }()
	default:
		return
	}

	bounded, cancel := context.WithTimeout(r.Context(), signalBudget)
	defer cancel()
	ctx := signalContext{bounded}
	if ctx.Err() != nil {
		return
	}
	// A context alone does not bound a blocking body read. The trusted
	// serving layer must preserve the already enforced transport deadline.
	ceiling, _ := ctx.Deadline()
	if err := h.bodyBudget(w, ceiling); err != nil || ctx.Err() != nil {
		return
	}
	payload, ok := readSignal(r.Body, r.ContentLength)
	if !ok || ctx.Err() != nil {
		return
	}
	installation, ok := h.admission.Installation(ctx)
	if !ok || ctx.Err() != nil {
		return
	}
	proof, ok := h.permits.Authenticate(payload.permit, payload.trade, installation, h.clock())
	if !ok || ctx.Err() != nil {
		return
	}
	invoice, ok := h.admission.Invoice(ctx, payload.trade)
	if !ok || ctx.Err() != nil || invoice.TradeID != payload.trade ||
		invoice.Installation != installation ||
		!h.permits.MatchesEligibleInvoice(payload.permit, invoice, h.clock()) {
		return
	}
	if ctx.Err() == nil {
		_ = h.write(ctx, FirstWrite{TradeID: payload.trade, AuthenticatedPermit: proof})
	}
}

// Preserve cancellation and the deadline, without inheriting request
// values (which middleware may have associated with identity or headers).
type signalContext struct{ context.Context }

func (signalContext) Value(any) any { return nil }

func (h *SignalHandler) admits(r *http.Request) bool {
	if r == nil || r.Method != http.MethodPost || r.TLS == nil || r.URL == nil ||
		r.RequestURI != SignalPath || r.URL.Path != SignalPath ||
		r.URL.IsAbs() || r.URL.Host != "" || r.URL.Opaque != "" || r.URL.User != nil ||
		r.URL.RawPath != "" || r.URL.RawQuery != "" || r.URL.ForceQuery ||
		r.URL.Fragment != "" || r.URL.RawFragment != "" ||
		len(r.TransferEncoding) != 0 || len(r.Trailer) != 0 ||
		r.Body == nil || r.ContentLength < 1 || r.ContentLength > maxSignalBody {
		return false
	}

	origin, oneOrigin := singleSignalHeader(r.Header, "Origin")
	kind, oneKind := singleSignalHeader(r.Header, "Content-Type")
	if !oneOrigin || !oneKind || kind != "application/json" || !h.permits.ingressMatches(r.Host, origin) {
		return false
	}
	for key := range r.Header {
		switch {
		case strings.EqualFold(key, "Cookie"), strings.EqualFold(key, "Authorization"),
			strings.EqualFold(key, "Proxy-Authorization"), strings.EqualFold(key, "Content-Encoding"),
			strings.EqualFold(key, "Trailer"):
			return false
		}
	}
	return true
}

func singleSignalHeader(h http.Header, name string) (string, bool) {
	var result string
	var seen bool
	for key, values := range h {
		if strings.EqualFold(key, name) {
			if seen || len(values) != 1 {
				return "", false
			}
			result, seen = values[0], true
		}
	}
	return result, seen
}

type signalPayload struct{ trade, permit string }

func readSignal(body io.Reader, declared int64) (signalPayload, bool) {
	raw, err := io.ReadAll(io.LimitReader(body, maxSignalBody+1))
	if err != nil || len(raw) > maxSignalBody || int64(len(raw)) != declared {
		return signalPayload{}, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return signalPayload{}, false
	}

	var p signalPayload
	var gotTrade, gotPermit bool
	for d.More() {
		name, err := d.Token()
		if err != nil {
			return signalPayload{}, false
		}
		key, ok := name.(string)
		if !ok {
			return signalPayload{}, false
		}
		val, err := d.Token()
		value, ok := val.(string)
		if err != nil || !ok {
			return signalPayload{}, false
		}
		switch key {
		case "trade_id":
			if gotTrade {
				return signalPayload{}, false
			}
			p.trade, gotTrade = value, true
		case "permit":
			if gotPermit {
				return signalPayload{}, false
			}
			p.permit, gotPermit = value, true
		default:
			return signalPayload{}, false
		}
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return signalPayload{}, false
	}
	if _, err := d.Token(); err != io.EOF {
		return signalPayload{}, false
	}
	if !gotTrade || !gotPermit || !validTradeID(p.trade) || len(p.permit) != encodedSize {
		return signalPayload{}, false
	}
	return p, true
}
