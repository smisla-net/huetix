package merchant

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
)

var (
	paidV1HandlerPath = regexp.MustCompile("^/[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)*$")
	errPaidV1Handler  = errors.New("invalid paid-v1 HTTPS handler configuration")
)

// PaidV1Credit contains the exact verified receipt and independently saved
// USD/USDT-BSC order terms. Its key version came from local custody, not
// the v1 wire. It does not contain credentials or the raw message.
type PaidV1Credit struct {
	Event      PaidV1Event
	KeyVersion int64
	Recipient  string
	USD        string
	USDT       string
}

type PaidV1CommitKind uint8

const (
	PaidV1CommitNew PaidV1CommitKind = iota + 1
	PaidV1CommitExactReplay
)

// PaidV1CommitReceipt is read back by the merchant's own store after known
// commit. EffectCount is the number of durable merchant credits for this
// unique (project, trade ID, paid) event, not a count of HTTP requests.
type PaidV1CommitReceipt struct {
	Credit      PaidV1Credit
	Kind        PaidV1CommitKind
	EffectCount uint8
}

// PaidV1Lookup must select exactly one previously confirmed order by the
// configured project ID and untrusted trade-ID hint, including the key
// from the order's independently known frozen version. Never scan projects,
// fall back to a current key or provision a binding from a delivery.
type PaidV1Lookup func(ctx context.Context, projectID, tradeID string) (PaidV1Binding, error)

// PaidV1Commit owns the merchant's transactional boundary. In the same
// transaction, recheck the saved project/order/terms/key version, persist
// receipt and effect together, and refuse conflicting bytes or terms. An
// exact replay is confirmed only if its original single durable effect is
// still present. Return an error on unknown commit or ambiguous readback.
// Passing an event here never means that Huetix has seen an ACK.
type PaidV1Commit func(context.Context, PaidV1Credit) (PaidV1CommitReceipt, error)

// PaidV1HandlerConfig binds one dedicated direct HTTPS endpoint to one
// project. HTTPSAuthority is a lowercase DNS name with optional exact :443;
// Path is the exact unescaped callback path. Use server read/write timeouts.
type PaidV1HandlerConfig struct {
	HTTPSAuthority string
	Path           string
	ProjectID      string
	LookupSaved    PaidV1Lookup
	CommitPaid     PaidV1Commit
}

// NewPaidV1Handler adapts the existing v1 verifier to a merchant-owned
// endpoint. It never listens, creates a store, retries, sends a request or
// changes an order itself. The caller's store determines durable semantics.
// Do not use plaintext TLS termination or caller-supplied forwarded headers
// in place of the exact authenticated TLS route.
func NewPaidV1Handler(cfg PaidV1HandlerConfig) (http.Handler, error) {
	if cfg.LookupSaved == nil || cfg.CommitPaid == nil {
		return nil, errPaidV1Handler
	}
	handler, ok := paidEndpoint(cfg.HTTPSAuthority, cfg.Path, cfg.ProjectID, func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		delivery, err := ReadPaidV1(r)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if ctx.Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		binding, err := cfg.LookupSaved(ctx, cfg.ProjectID, delivery.TradeIDHint())
		if err != nil || binding.ProjectID != cfg.ProjectID {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		event, err := delivery.Verify(binding)
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if ctx.Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		credit := PaidV1Credit{Event: event, KeyVersion: binding.KeyVersion, Recipient: binding.Saved.Address,
			USD: binding.Saved.Money, USDT: binding.Saved.Amount}
		receipt, err := cfg.CommitPaid(ctx, credit)
		if err != nil || ctx.Err() != nil || receipt.Credit != credit || receipt.EffectCount != 1 ||
			(receipt.Kind != PaidV1CommitNew && receipt.Kind != PaidV1CommitExactReplay) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		// Stock Huetix requires exactly 200. No email/redirect/other status
		// can stand in for a confirmed identical durable merchant effect.
		w.WriteHeader(http.StatusOK)
	})
	if !ok {
		return nil, errPaidV1Handler
	}
	return handler, nil
}

// All stock paid callbacks require the exact configured HTTPS route.
func paidEndpoint(name, path, project string, handler http.HandlerFunc) (http.Handler, bool) {
	_, authority, originErr := parseOrigin("https://" + name)
	host, port, explicit := strings.Cut(name, ":")
	_, literalErr := netip.ParseAddr(host) // same literal-address exclusion as the stock callback sender
	if originErr != nil || authority != name || literalErr == nil || (explicit && port != "443") ||
		len(path) > 128 || !paidV1HandlerPath.MatchString(path) ||
		!projectPattern.MatchString(project) || handler == nil {
		return nil, false
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r == nil || r.TLS == nil || !r.TLS.HandshakeComplete || r.TLS.ServerName != host ||
			r.Host != authority || r.Method != http.MethodPost || r.RequestURI != path ||
			r.URL == nil || r.URL.IsAbs() || r.URL.Path != path || r.URL.RawPath != "" ||
			r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.Fragment != "" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		handler(w, r)
	}), true
}
