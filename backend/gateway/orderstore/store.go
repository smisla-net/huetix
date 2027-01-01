// Package orderstore persists fixed BSC USDT invoices and their amount reservations.
package orderstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
	"github.com/smisla-net/huetix/backend/gateway/linkv2"
	"github.com/shopspring/decimal"
)

const (
	ChainID       = 56
	TokenContract = "0x55d398326f99059ff775485246999027b3197955"
	AmountPolicy  = "m0-usdt-cent-allocation-v1"
	invoiceTTL    = 1200 * time.Second
	maxRaw        = "115792089237316195423570985008687907853269984665640564039457584007913129639935"
)

var (
	ErrInvalid         = errors.New("invalid order intent")
	ErrMissing         = errors.New("order not found")
	ErrIntentConflict  = errors.New("order intent conflict")
	ErrAmountCapacity  = errors.New("no free order amount")
	ErrPaymentNotReady = errors.New("payment not ready")
	ErrUnavailable     = errors.New("order storage unavailable")
	ErrCommitUnknown   = errors.New("order commit result unknown")
)

type Intent struct {
	ExternalOrderID string
	PriceUSD        string
	// BSCUSDTManualQuote holds the verified, immutable terms of a capped Workspace link.
	BSCUSDTManualQuote *linkv2.Quote
}

type Quote struct {
	RateUSDPerUSDT string
	SourceVersion  string
	ObservedAt     time.Time
}

type Order struct {
	TradeID, ProjectID, ExternalOrderID, Recipient, TokenContract  string
	PayableRaw, PriceUSD, RateUSDPerUSDT, BaseUSDT, AdjustmentUSDT string
	PayableUSDT, AmountPolicy, QuoteSourceVersion, Status          string
	PaymentURL                                                     string
	ChainID, StartHeight, CallbackVersion                          int64
	CreatedAt, ExpiresAt, QuoteObservedAt                          time.Time
	TON                                                            *TONInvoice
}

// IssueCheck runs only for a new invoice, after locking its project and
// resolving replays. A Workspace source rotation or pause cannot hide history.
type IssueCheck func(context.Context, *sql.Tx, string) error
type BSCReadiness func(context.Context, string) (bool, error)

type Store struct {
	SelectBSC      func() (BSCReadiness, IssueCheck)
	checkIssue     IssueCheck
	DB             *sql.DB
	Quote          func(context.Context) (Quote, error)
	Ready          func(context.Context, string) (bool, error)
	CheckoutOrigin string
	TONCatalog     bool
	TONReady       func(string) bool
	CheckTON       func(context.Context, *sql.Tx, string, string) (bool, error)
	TONQuote       func(context.Context) (TONQuote, error)
	TONUSDTQuote   func(context.Context) (TONQuote, error)
}

// Create accepts a project ID resolved and authorized by the calling surface.
// The bool distinguishes newly committed invoices from idempotent reads.
func (s *Store) Create(ctx context.Context, projectID string, intent Intent) (Order, bool, error) {
	return s.create(ctx, projectID, intent, nil)
}

// CreateAuthorized lets the merchant surface recheck its grant in the same
// transaction as the order. authorize must bind the grant to projectID and
// lock it against revocation until the callback completes.
func (s *Store) CreateAuthorized(ctx context.Context, projectID string, intent Intent,
	authorize func(context.Context, *sql.Tx, string) error) (Order, bool, error) {
	if authorize == nil {
		return Order{}, false, ErrInvalid
	}
	return s.create(ctx, projectID, intent, authorize)
}

func (s *Store) create(ctx context.Context, projectID string, intent Intent,
	authorize func(context.Context, *sql.Tx, string) error) (Order, bool, error) {
	price, err := normalizePrice(intent.PriceUSD)
	if err != nil || projectID == "" || !validExternalID(intent.ExternalOrderID) {
		return Order{}, false, ErrInvalid
	}
	// The replay check precedes external readiness and quote reads, so a
	// temporary RPC or quote outage cannot hide a previously committed order.
	prior, err := s.getForCreate(ctx, projectID, intent.ExternalOrderID, price, authorize)
	if !errors.Is(err, ErrMissing) {
		return prior, false, err
	}
	if s.SelectBSC != nil {
		bound := *s
		bound.Ready, bound.checkIssue = s.SelectBSC()
		s = &bound
	}
	if s.Ready == nil || (s.Quote == nil && intent.BSCUSDTManualQuote == nil) {
		return Order{}, false, ErrPaymentNotReady
	}
	var address sql.NullString
	err = s.DB.QueryRowContext(ctx, `SELECT current_address FROM huetix_m0.projects WHERE id = $1`, projectID).Scan(&address)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (!address.Valid || strings.EqualFold(address.String, TokenContract))) {
		return Order{}, false, ErrPaymentNotReady
	}
	if err != nil {
		return Order{}, false, ErrUnavailable
	}
	quote, base, maxStep, err := s.bscIssuanceQuote(ctx, price, intent.BSCUSDTManualQuote)
	if err != nil {
		return Order{}, false, err
	}
	if raw := base.Shift(18).StringFixed(0); len(raw) > len(maxRaw) || (len(raw) == len(maxRaw) && raw > maxRaw) {
		return Order{}, false, ErrPaymentNotReady
	}
	origin, err := checkoutOrigin(s.CheckoutOrigin)
	if err != nil {
		return Order{}, false, err
	}
	if ready, err := s.Ready(ctx, address.String); err != nil || !ready {
		return Order{}, false, ErrPaymentNotReady
	}
	return s.allocate(ctx, projectID, intent.ExternalOrderID, price, base, quote, origin, address.String, maxStep, authorize)
}

func (s *Store) bscIssuanceQuote(ctx context.Context, price decimal.Decimal, manual *linkv2.Quote) (Quote, decimal.Decimal, int64, error) {
	if manual != nil {
		if manual.USD != price.StringFixed(2) || manual.Validate() != nil {
			return Quote{}, decimal.Zero, 0, ErrInvalid
		}
		allocation, err := manual.ManualBSCAllocation()
		if err != nil {
			return Quote{}, decimal.Zero, 0, ErrInvalid
		}
		base, err := decimal.NewFromString(allocation.BaseAsset())
		if err != nil {
			return Quote{}, decimal.Zero, 0, ErrInvalid
		}
		// The USD rate is the saved valuation input. The base USDT is derived
		// directly from the customer currency and its saved manual rate.
		at, _ := time.Parse(time.RFC3339Nano, manual.Observed)
		return Quote{RateUSDPerUSDT: manual.USDPrice, SourceVersion: manual.Source, ObservedAt: at}, base, int64(allocation.AdjustmentCap()), nil
	}
	quote, err := s.Quote(ctx)
	if err != nil {
		return Quote{}, decimal.Zero, 0, ErrPaymentNotReady
	}
	rate, err := decimal.NewFromString(quote.RateUSDPerUSDT)
	if !plainDecimal(quote.RateUSDPerUSDT, 0, 64) || err != nil || !rate.IsPositive() ||
		quote.SourceVersion == "" || strings.TrimSpace(quote.SourceVersion) != quote.SourceVersion || quote.ObservedAt.IsZero() {
		return Quote{}, decimal.Zero, 0, ErrPaymentNotReady
	}
	return quote, baseAmount(price, rate), defaultBSCAllocationStep, nil
}

func checkoutOrigin(value string) (string, error) {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", ErrPaymentNotReady
	}
	return "https://" + u.Host, nil
}

func validExternalID(id string) bool {
	return id != "" && len(id) <= 128 && utf8.ValidString(id) &&
		strings.TrimSpace(id) == id && strings.IndexFunc(id, unicode.IsControl) < 0
}

// plainDecimal accepts the existing positive USD spelling and an exact quote
// observation with no exponent. maxScale zero permits any scale.
func plainDecimal(in string, maxScale, maxLength int) bool {
	if in == "" || len(in) > maxLength {
		return false
	}
	whole, fraction, dot := strings.Cut(in, ".")
	if whole == "" || (len(whole) > 1 && whole[0] == '0') ||
		(dot && (fraction == "" || (maxScale != 0 && len(fraction) > maxScale))) {
		return false
	}
	for _, segment := range []string{whole, fraction} {
		for _, digit := range segment {
			if digit < '0' || digit > '9' {
				return false
			}
		}
	}
	return true
}

func normalizePrice(input string) (decimal.Decimal, error) {
	if !plainDecimal(input, 2, 32) {
		return decimal.Zero, ErrInvalid
	}
	price, err := decimal.NewFromString(input)
	if err != nil || !price.IsPositive() || len(price.StringFixed(2)) > 32 {
		return decimal.Zero, ErrInvalid
	}
	return price, nil
}

func baseAmount(price, rate decimal.Decimal) decimal.Decimal {
	amount := price.DivRound(rate, 2)
	return decimal.Max(amount, decimal.New(1, -2))
}

// Match the canonical legacy asset, not every order on BSC. The original
// pre-TON schema has no method column; chain and pinned contract identify its
// only accepted EVM rail in both schemas.
const legacyBSCOrderPredicate = "chain_id = 56 AND token_contract = '" + TokenContract + "'"

// The fixed-fiat amount policy is already persisted in the base orders
// table and is not an admission flag. Recognize it without referring to any
// lab-only column. Trade/catalog reads must not relabel an invoice as USD.
const fixedFiatBSCOrderPolicy = "bsc-usdt-fiat-cent-half-up-v1"
const legacyBSCUSDReadPredicate = legacyBSCOrderPredicate + " AND amount_policy NOT IN ('" +
	fixedFiatBSCOrderPolicy + "','" + fiatorder.ManualAmountAlgorithmV2 + "')"

// BSC uses its canonical chain/contract as the method discriminator so the
// metadata probe still works on the original pre-TON schema. No implicit
// inference of other method IDs and no nullable monetary value is decoded.
const bscUSDIntentIdentitySQL = `SELECT trade_id,(` + legacyBSCOrderPredicate + `) IS TRUE,amount_policy,price_usd IS NOT NULL
 FROM huetix_m0.orders WHERE project_id=$1 AND external_order_id=$2`

const effectiveOrderStatus = `CASE WHEN status = 'waiting' AND expires_at <= clock_timestamp() THEN 'expired' ELSE status END`

const columns = `trade_id, project_id, external_order_id, recipient, token_contract,
    trunc(payable_raw)::text, price_usd::text, rate_usd_per_usdt::text, COALESCE(base_usdt::text, ''),
    COALESCE(adjustment_usdt::text, ''), payable_usdt::text, amount_policy, quote_source_version,
    ` + effectiveOrderStatus + `,
    payment_url, chain_id, start_height, callback_version, created_at, expires_at, quote_observed_at`

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func lookup(ctx context.Context, q queryer, byTrade bool, first, external string) (Order, error) {
	query := `SELECT ` + columns + ` FROM huetix_m0.orders WHERE project_id = $1 AND external_order_id = $2 AND ` + legacyBSCUSDReadPredicate
	args := []any{first, external}
	if byTrade {
		query = `SELECT ` + columns + ` FROM huetix_m0.orders WHERE trade_id = $1 AND ` + legacyBSCUSDReadPredicate
		args = []any{first}
	}
	var o Order
	err := q.QueryRowContext(ctx, query, args...).Scan(&o.TradeID, &o.ProjectID, &o.ExternalOrderID, &o.Recipient, &o.TokenContract,
		&o.PayableRaw, &o.PriceUSD, &o.RateUSDPerUSDT, &o.BaseUSDT, &o.AdjustmentUSDT, &o.PayableUSDT, &o.AmountPolicy,
		&o.QuoteSourceVersion, &o.Status, &o.PaymentURL, &o.ChainID, &o.StartHeight, &o.CallbackVersion, &o.CreatedAt,
		&o.ExpiresAt, &o.QuoteObservedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Order{}, ErrMissing
	}
	if err != nil {
		return Order{}, ErrUnavailable
	}
	o.CreatedAt, o.ExpiresAt, o.QuoteObservedAt = o.CreatedAt.UTC(), o.ExpiresAt.UTC(), o.QuoteObservedAt.UTC()
	return o, nil
}

func (s *Store) Get(ctx context.Context, projectID, externalID string) (Order, error) {
	if s == nil || s.DB == nil {
		return Order{}, ErrUnavailable
	}
	if projectID == "" || !validExternalID(externalID) {
		return Order{}, ErrMissing
	}
	return s.lookup(ctx, s.DB, false, projectID, externalID)
}

func (s *Store) GetByTradeID(ctx context.Context, tradeID string) (Order, error) {
	if s == nil || s.DB == nil {
		return Order{}, ErrUnavailable
	}
	if tradeID == "" || len(tradeID) > 128 || !utf8.ValidString(tradeID) || strings.IndexFunc(tradeID, unicode.IsControl) >= 0 {
		return Order{}, ErrMissing
	}
	return s.lookup(ctx, s.DB, true, tradeID, "")
}

func sameIntent(prior Order, price decimal.Decimal, err error) (Order, error) {
	return sameTypedIntent(prior, price, "usdt.bep20", err)
}

func sameTypedIntent(prior Order, price decimal.Decimal, method string, err error) (Order, error) {
	if err != nil {
		return Order{}, err
	}
	saved, err := decimal.NewFromString(prior.PriceUSD)
	if err != nil {
		return Order{}, ErrUnavailable
	}
	savedMethod := "usdt.bep20"
	if prior.TON != nil {
		savedMethod = prior.TON.Rail()
	}
	if !saved.Equal(price) || method != savedMethod {
		return Order{}, ErrIntentConflict
	}
	return prior, nil
}

// matchLockedBSCUSDIntent is used with the existing project row held and
// the ordinary transaction authorization already rechecked. Both initial
// wire replay and the allocator's final recheck see the entire same-project
// idempotency namespace, not just rows parsable by their own USD decoder.
func matchLockedBSCUSDIntent(ctx context.Context, tx *sql.Tx, project, external string, price decimal.Decimal) (Order, error) {
	var trade, policy string
	var bsc, hasUSD bool
	err := tx.QueryRowContext(ctx, bscUSDIntentIdentitySQL, project, external).Scan(&trade, &bsc, &policy, &hasUSD)
	if errors.Is(err, sql.ErrNoRows) {
		return Order{}, ErrMissing
	}
	if err != nil || trade == "" || policy == "" {
		return Order{}, ErrUnavailable
	}
	if policy == fiatorder.ManualAmountAlgorithmV2 {
		// Read the additional stored projection only after observing the
		// explicit common typed policy. Ordinary pre-fiat schema and rows
		// therefore never reference later optional columns on this path.
		if !bsc || hasUSD || !validCommonFiatLegacyConflict(ctx, tx, trade, project, external) {
			return Order{}, ErrUnavailable
		}
		return Order{}, ErrIntentConflict
	}
	if !bsc || policy == fixedFiatBSCOrderPolicy {
		return Order{}, ErrIntentConflict
	}
	if !hasUSD {
		// Malformed legacy facts are a held obligation, never a fresh slot.
		return Order{}, ErrUnavailable
	}
	prior, err := lookup(ctx, tx, false, project, external)
	if errors.Is(err, ErrMissing) || (err == nil && (prior.TradeID != trade || prior.ProjectID != project ||
		prior.ExternalOrderID != external || prior.AmountPolicy != policy)) {
		return Order{}, ErrUnavailable
	}
	return sameIntent(prior, price, err)
}

// validCommonFiatLegacyConflict qualifies the one already authorized typed
// identity in a single statement snapshot under the existing project lock.
// Do not accept a tag alone or let failure become "missing" and allocate.
// The stored URL is checked only structurally; nothing is returned to v1.
func validCommonFiatLegacyConflict(ctx context.Context, tx *sql.Tx, trade, project, external string) bool {
	if !fixedFiatReadTradeID.MatchString(trade) || !fixedFiatReadProjectID.MatchString(project) || !validExternalID(external) {
		return false
	}
	const q = fixedFiatSavedReadSQL + `
	 AND o.project_id=$1 AND o.external_order_id=$2 AND o.trade_id=$3
	 AND o.amount_policy='` + fiatorder.ManualAmountAlgorithmV2 + `' AND o.start_height>0`
	var row fiatorder.CheckoutRowV2
	var storedProject, storedRef string
	var shaped bool
	var raw, link, profile, policy, terms, base, adjustment, source sql.NullString
	var observed sql.NullTime
	err := tx.QueryRowContext(ctx, q, project, external, trade).Scan(
		&row.TradeID, &storedProject, &storedRef, &row.Method, &row.Recipient, &raw, &link,
		&row.CreatedAt, &row.ExpiresAt, &row.Status, &shaped, &profile, &policy, &terms, &base, &adjustment, &source, &observed,
	)
	if err != nil || !shaped || row.TradeID != trade || storedProject != project || storedRef != external ||
		!raw.Valid || !link.Valid || profile.String != FixedFiatCallbackProfileV3 ||
		policy.String != fiatorder.ManualAmountAlgorithmV2 || !terms.Valid || !source.Valid || !observed.Valid {
		return false
	}
	origin, found := strings.CutSuffix(link.String, "/pay/checkout/"+trade)
	normalized, err := checkoutOrigin(origin)
	if !found || err != nil || normalized != origin {
		return false
	}
	row.PayableRaw = raw.String
	_, err = projectSavedCommonManualFiat(row, project, terms.String, source.String, observed.Time, base, adjustment)
	return err == nil
}

func (s *Store) getForCreate(ctx context.Context, projectID, externalID string, price decimal.Decimal,
	authorize func(context.Context, *sql.Tx, string) error) (Order, error) {
	if s == nil || s.DB == nil {
		return Order{}, ErrUnavailable
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Order{}, ErrUnavailable
	}
	defer tx.Rollback()

	_, _, lockErr := lockBSCAllocationProject(ctx, tx, projectID)
	if lockErr != nil && !errors.Is(lockErr, ErrPaymentNotReady) {
		return Order{}, lockErr
	}
	if authorize != nil {
		// Preserve the ordinary scope/error contract even for a missing
		// project; never return a different merchant's stored identity.
		if err := authorize(ctx, tx, projectID); err != nil {
			return Order{}, err
		}
	}
	if lockErr != nil {
		return Order{}, ErrMissing
	}
	return matchLockedBSCUSDIntent(ctx, tx, projectID, externalID, price)
}

func randomTradeID() string {
	// The deployed checkout route expects exactly 18 alphanumeric characters.
	return rand.Text()[:18]
}
