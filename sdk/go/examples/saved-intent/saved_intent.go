// Package savedintent is a server-side USD/BSC USDT integration example for
// shops with a transactional order database. It only uses the supplied journal
// and the stock SDK client. Never pass buyer-provided project settings.
package savedintent

import (
	"context"
	"errors"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/smisla-net/huetix/sdk/go"
)

const (
	Method = "usdt.bep20"
	Token  = "0x55d398326f99059ff775485246999027b3197955"
)

var (
	ErrIntentRefused  = errors.New("shop intent not confirmed; do not dispatch or replace the reference")
	ErrBindingRefused = errors.New("invoice binding not confirmed; do not share a link")
	ErrReadback       = errors.New("issued invoice does not match the saved shop binding")
	projectID         = regexp.MustCompile(`^prj_[a-f0-9]{32}$`)
	tradeID           = regexp.MustCompile(`^[A-Za-z0-9]{18}$`)
	address           = regexp.MustCompile(`^0x[a-fA-F0-9]{40}$`)
	origin            = regexp.MustCompile(`^https://([a-z0-9.-]+)(:([1-9][0-9]{0,4}))?$`)
	label             = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	usd               = regexp.MustCompile(`^(0|[1-9][0-9]{0,28})(\.[0-9]{1,2})?$`)
	decimal18         = regexp.MustCompile(`^(0|[1-9][0-9]{0,77})(\.[0-9]{1,18})?$`)
)

// Intent is the exact durable pre-POST order expectation. The method and
// asset are pinned by this example. The key version is local configuration,
// not an API field or a secret; verify it against the shop configuration.
type Intent struct {
	CheckoutOrigin, ProjectID, ExternalOrderID, USDPrice string
	SigningKeyVersion                                    int32
}

// Binding is the immutable local callback expectation for one authenticated
// newly created invoice. It does not store buyer data or callback bytes.
type Binding struct {
	Intent
	TradeID, Recipient, IssuedUSD, PayableUSDT, PayableAtomic, RateUSDPerUSDT string
	ExpiresAt                                                                 int64
}

// Journal is an adapter to the shop's own database. Both methods must return
// only after confirming the local COMMIT, including exact immutable keys and
// values. A conflicting existing (project, external ID) is refused, not
// replaced. Bind additionally verifies the same already-reserved intent and
// unique (project, trade ID). A storage error is inconclusive, not a license
// to use the received invoice or to choose a different reference.
type Journal interface {
	Reserve(context.Context, Intent) (Intent, error)
	Bind(context.Context, Intent, Binding) (Binding, error)
}

type Prepared struct {
	saved   Intent
	journal Journal
}

func (p Prepared) Intent() Intent { return p.saved }

// Prepare is a local durable step, not a Create or read request. Call it
// before any HTTP. It rejects changed amount/origin/key version even when
// a previous Create response was lost and there is no local receipt yet.
func Prepare(ctx context.Context, j Journal, wanted Intent) (Prepared, error) {
	if ctx == nil || ctx.Err() != nil || j == nil || !validIntent(wanted) {
		return Prepared{}, ErrIntentRefused
	}
	saved, err := j.Reserve(ctx, wanted)
	if err != nil || saved != wanted || ctx.Err() != nil {
		return Prepared{}, ErrIntentRefused
	}
	return Prepared{saved: saved, journal: j}, nil
}

// request returns terms from the committed shop intent, without sending them.
func (p Prepared) request() (merchant.CreateOrderInput, error) {
	if !validIntent(p.saved) {
		return merchant.CreateOrderInput{}, ErrIntentRefused
	}
	return merchant.CreateOrderInput{ExternalOrderID: p.saved.ExternalOrderID, Money: p.saved.USDPrice, TradeType: Method}, nil
}

// VerifyFreshBinding independently confirms the exact invoice's frozen
// callback generation from trusted installation evidence. Create, GET,
// ConfirmProject and buyer/callback input do not prove it.
type VerifyFreshBinding func(context.Context, Binding) error

// CreateOnce uses the same configured credential for ConfirmProject and one
// explicit POST. It never retries, adopts an unbound 200 or returns a link.
// Preserve the first durable reservation on any inconclusive outcome.
func (p Prepared) CreateOnce(ctx context.Context, token string, verify VerifyFreshBinding) (Binding, error) {
	if ctx == nil || ctx.Err() != nil || p.journal == nil || verify == nil {
		return Binding{}, ErrBindingRefused
	}
	request, err := p.request()
	if err != nil {
		return Binding{}, err
	}
	c, err := merchant.NewClient(p.saved.CheckoutOrigin, token)
	if err != nil {
		return Binding{}, err
	}
	if err := c.ConfirmProject(ctx, p.saved.ProjectID); err != nil {
		return Binding{}, err
	}
	issued, err := c.CreateOrder(ctx, request)
	if err != nil {
		return Binding{}, err
	}
	return p.recordNew(ctx, issued, verify)
}

func (p Prepared) recordNew(ctx context.Context, issued merchant.Order, verify VerifyFreshBinding) (Binding, error) {
	if ctx == nil || ctx.Err() != nil || p.journal == nil || verify == nil ||
		issued.Created == nil || !*issued.Created || issued.Status != merchant.Waiting {
		return Binding{}, ErrBindingRefused
	}
	expect, ok := bindingFrom(p.saved, issued)
	if !ok || verify(ctx, expect) != nil || ctx.Err() != nil {
		return Binding{}, ErrBindingRefused
	}
	saved, err := p.journal.Bind(ctx, p.saved, expect)
	if err != nil || saved != expect || ctx.Err() != nil {
		return Binding{}, ErrBindingRefused
	}
	return saved, nil
}

type Readback struct {
	Status merchant.OrderStatus
	Bound  bool
	Link   string // only a currently payable, exactly matched invoice
}

// Inspect compares an authenticated GET with the saved shop intent and
// already committed local binding. A valid but unbound GET is useful for
// reconciliation only: it never adopts the invoice or discloses a link.
func Inspect(saved Intent, binding *Binding, fetched merchant.Order, now time.Time) (Readback, error) {
	if now.IsZero() || fetched.Created != nil {
		return Readback{}, ErrReadback
	}
	got, ok := bindingFrom(saved, fetched)
	if !ok || (binding != nil && *binding != got) {
		return Readback{}, ErrReadback
	}
	out := Readback{Status: fetched.Status, Bound: binding != nil}
	if out.Bound && fetched.Status == merchant.Waiting && fetched.ExpiredAt > now.Unix() {
		out.Link = fetched.PaymentURL
	}
	return out, nil
}

type savedOrderReader interface {
	ConfirmProject(context.Context, string) error
	GetOrder(context.Context, string) (merchant.Order, error)
}

// ReadSaved reconciles an earlier Create using the locally persisted intent.
// Supply a binding only after confirming its original durable local COMMIT.
// It uses the same configured bearer for strict project confirmation and one
// GET; it does not reserve, bind, create, retry, or infer a callback or credit.
func ReadSaved(ctx context.Context, token string, saved Intent, binding *Binding) (Readback, error) {
	if ctx == nil || ctx.Err() != nil || !validIntent(saved) {
		return Readback{}, ErrReadback
	}
	client, err := merchant.NewClient(saved.CheckoutOrigin, token)
	if err != nil {
		return Readback{}, err
	}
	return readSaved(ctx, client, saved, binding, time.Now)
}

func readSaved(ctx context.Context, client savedOrderReader, saved Intent, binding *Binding, now func() time.Time) (Readback, error) {
	if ctx == nil || ctx.Err() != nil || !validIntent(saved) || client == nil || now == nil {
		return Readback{}, ErrReadback
	}
	if binding != nil {
		retained := *binding
		if retained.Intent != saved || !tradeID.MatchString(retained.TradeID) {
			return Readback{}, ErrReadback
		}
		binding = &retained
	}
	if err := client.ConfirmProject(ctx, saved.ProjectID); err != nil {
		return Readback{}, err
	}
	if err := ctx.Err(); err != nil {
		return Readback{}, err
	}
	current, err := client.GetOrder(ctx, saved.ExternalOrderID)
	if err != nil {
		return Readback{}, err
	}
	if err := ctx.Err(); err != nil {
		return Readback{}, err
	}
	return Inspect(saved, binding, current, now())
}

func validIntent(i Intent) bool {
	if !projectID.MatchString(i.ProjectID) || i.SigningKeyVersion < 1 ||
		i.ExternalOrderID == "" || len(i.ExternalOrderID) > 128 || !utf8.ValidString(i.ExternalOrderID) ||
		strings.TrimSpace(i.ExternalOrderID) != i.ExternalOrderID || strings.IndexFunc(i.ExternalOrderID, unicode.IsControl) >= 0 ||
		!usd.MatchString(i.USDPrice) || !strings.ContainsAny(i.USDPrice, "123456789") || len(i.CheckoutOrigin) > 263 {
		return false
	}
	host := origin.FindStringSubmatch(i.CheckoutOrigin)
	if host == nil || len(host[1]) > 253 || !strings.Contains(host[1], ".") {
		return false
	}
	for _, part := range strings.Split(host[1], ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	if host[3] != "" {
		v, err := strconv.ParseUint(host[3], 10, 16)
		return err == nil && v > 0
	}
	return true
}

func atomic(amount string) string {
	w, f, _ := strings.Cut(amount, ".")
	return strings.TrimLeft(w+f+strings.Repeat("0", 18-len(f)), "0")
}

func usdCents(amount string) string {
	w, f, _ := strings.Cut(amount, ".")
	return strings.TrimLeft(w+f+strings.Repeat("0", 2-len(f)), "0")
}

func bindingFrom(i Intent, o merchant.Order) (Binding, bool) {
	if !validIntent(i) || o.ExternalOrderID != i.ExternalOrderID || !tradeID.MatchString(o.TradeID) ||
		o.PaymentURL != i.CheckoutOrigin+"/pay/checkout/"+o.TradeID || o.TradeType != Method ||
		o.Fiat != "USD" || o.Crypto != "USDT" || o.RateUnit != "USD/USDT" ||
		o.ChainID == nil || *o.ChainID != 56 || o.TokenContract == nil ||
		!strings.EqualFold(*o.TokenContract, Token) ||
		o.Decimals != nil && *o.Decimals != 18 || o.PaymentContract != nil || o.Memo != nil ||
		o.MemoRequired != nil && *o.MemoRequired || !address.MatchString(o.Address) ||
		o.Address[2:] == strings.Repeat("0", 40) || o.ExpiredAt <= 0 ||
		o.Status < merchant.Waiting || o.Status > merchant.Cancelled ||
		!usd.MatchString(o.Money) || usdCents(o.Money) != usdCents(i.USDPrice) ||
		!decimal18.MatchString(o.Amount) || !decimal18.MatchString(o.Rate) || !strings.ContainsAny(o.Rate, "123456789") {
		return Binding{}, false
	}
	raw := atomic(o.Amount)
	if len(raw) == 0 || len(raw) > 78 || (o.AmountRaw != nil && *o.AmountRaw != raw) {
		return Binding{}, false
	}
	n, ok := new(big.Int).SetString(raw, 10)
	if !ok || n.Sign() <= 0 || n.BitLen() > 256 {
		return Binding{}, false
	}
	return Binding{Intent: i, TradeID: o.TradeID, Recipient: o.Address, IssuedUSD: o.Money,
		PayableUSDT: o.Amount, PayableAtomic: raw, RateUSDPerUSDT: o.Rate, ExpiresAt: o.ExpiredAt}, true
}
