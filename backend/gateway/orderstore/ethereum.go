package orderstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"math/big"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/shopspring/decimal"
)

type EthereumInvoice struct {
	ProjectID, ExternalOrderID, TradeID, Method, Network, TokenContract string
	Recipient, RecipientHex, PriceUSD, Rate, Base, Adjustment, Amount   string
	Raw, Policy, QuoteSource, Status, PaymentURL, TxID                  string
	CreatedAt, ExpiresAt, QuoteAt                                       time.Time
}

// EthereumBuyerProgress is private to the exact checkout read. No proof
// identity, sender, or merchant data is included in the buyer response.
type EthereumBuyerProgress struct {
	Delegated, NetworkConfirmed bool
	PreviewWatchHeld            sql.NullBool
}

type EthereumQuote struct {
	Rate, SourceVersion string
	ObservedAt          time.Time
}

// EthereumStore persists in the shared orders namespace. Its readiness/registration
// callbacks are wired by the normal runtime, never by an HTTP request.
type EthereumStore struct {
	DB              *sql.DB
	Native          bool
	DelegatedSchema bool
	NativeRoute     func(ctx context.Context, project, recipient string) (EthereumNativeRoute, bool, error)
	CheckoutOrigin  string
	Issuance        func(method string) bool
	Quote           func(ctx context.Context, method string) (EthereumQuote, error)
	Ready           func(ctx context.Context, tx *sql.Tx, method, recipient string, now time.Time) (bool, error)
	CheckIssue      func(context.Context, *sql.Tx, string) (bool, error)
}

const ethInvoiceColumns = `
o.project_id,o.external_order_id,o.trade_id,o.method,o.eth_recipient_display,o.eth_recipient_hex,
o.price_usd::text,o.eth_rate::text,o.eth_base::text,o.eth_adjustment::text,o.eth_amount::text,
trunc(o.payable_raw)::text,o.amount_policy,o.quote_source_version,` + effectiveOrderStatus + `,o.payment_url,
coalesce(e.eth_tx_id,''),o.created_at,o.expires_at,o.quote_observed_at`

func (s *EthereumStore) columns() string {
	if s.Native && s.DelegatedSchema {
		return strings.Replace(ethInvoiceColumns, "coalesce(e.eth_tx_id,'')", "coalesce(e.eth_tx_id,e.eth_native_tx_id,e.eth_delegated_tx_id,'')", 1)
	}
	if !s.Native {
		return ethInvoiceColumns
	}
	return strings.Replace(ethInvoiceColumns, "coalesce(e.eth_tx_id,'')", "coalesce(e.eth_tx_id,e.eth_native_tx_id,'')", 1)
}

type ethRowScanner interface{ Scan(...any) error }

func readEthereumInvoice(row ethRowScanner, buyer *EthereumBuyerProgress) (EthereumInvoice, error) {
	var v EthereumInvoice
	columns := []any{
		&v.ProjectID, &v.ExternalOrderID, &v.TradeID, &v.Method, &v.Recipient, &v.RecipientHex,
		&v.PriceUSD, &v.Rate, &v.Base, &v.Adjustment, &v.Amount, &v.Raw, &v.Policy, &v.QuoteSource, &v.Status,
		&v.PaymentURL, &v.TxID, &v.CreatedAt, &v.ExpiresAt, &v.QuoteAt,
	}
	if buyer != nil {
		columns = append(columns, &buyer.Delegated, &buyer.NetworkConfirmed, &buyer.PreviewWatchHeld)
	}
	if err := row.Scan(columns...); err != nil {
		return EthereumInvoice{}, err
	}
	v.Network = ethrail.Network
	token, ok := ethrail.Lookup(v.Method)
	if !ok {
		return EthereumInvoice{}, ErrUnavailable
	}
	v.TokenContract = token.Contract
	if v.Status == "paid" && v.TxID == "" {
		return EthereumInvoice{}, ErrUnavailable
	}
	return v, nil
}

func (s *EthereumStore) lookup(ctx context.Context, db queryer, project, key string, trade bool, buyer *EthereumBuyerProgress) (EthereumInvoice, error) {
	if project == "" && !trade {
		return EthereumInvoice{}, ErrMissing
	}
	columns := s.columns()
	if buyer != nil {
		if s.Native && s.DelegatedSchema {
			// The deferred reciprocal FK binds the saved profile to the
			// exact immutable sidecar. Finalized proof and invoice come
			// from one statement snapshot even with issuance OFF.
			columns += ", o.eth_delegated_enrollment_id IS NOT NULL, " + ethBuyerPendingFinalizedProof
		} else {
			columns += ", false, false"
		}
		columns += ", " + ethBuyerPreviewWatchHeld
	}
	v, err := readEthereumInvoice(db.QueryRowContext(ctx, `SELECT `+columns+`
FROM huetix_m0.orders o LEFT JOIN huetix_m0.payment_effects e ON (e.project_id,e.trade_id)=(o.project_id,o.trade_id)
WHERE o.eth_typed AND ($1='' OR o.project_id=$1)
 AND (CASE WHEN $3 THEN o.trade_id ELSE o.external_order_id END)=$2`, project, key, trade), buyer)
	if errors.Is(err, sql.ErrNoRows) {
		return EthereumInvoice{}, ErrMissing
	}
	if err != nil {
		return EthereumInvoice{}, ErrUnavailable
	}
	return v, nil
}

func (s *EthereumStore) Get(ctx context.Context, project, externalID string) (EthereumInvoice, error) {
	return s.lookup(ctx, s.DB, project, externalID, false, nil)
}
func (s *EthereumStore) GetByTrade(ctx context.Context, tradeID string) (EthereumInvoice, error) {
	return s.lookup(ctx, s.DB, "", tradeID, true, nil)
}

// The optional in-memory observing hint can outlive a newly held scope.
// Read its exact watch primary key in the existing buyer statement, even if
// the scanner has not yet retracted a cached hint. NULL is not a known
// healthy or held watch. Neither flag value is evidence of a transfer.
const ethBuyerPreviewWatchHeld = `CASE WHEN o.status IN ('waiting','expired') THEN (
 SELECT w.held FROM huetix_m0.eth_scan_watch w
 WHERE (w.method,w.recipient_hex)=(o.method,o.eth_recipient_hex)
) END`

// Discovery jobs on their own do not prove a successful retained credit.
// Buyer Info and explicit owner diagnostics share this predicate for open
// delegated invoices. It does not run for ordinary native, token, owner
// history, merchant or pre-delegation-schema reads.
const ethBuyerPendingFinalizedProof = `CASE
 WHEN o.eth_delegated_enrollment_id IS NULL OR o.method<>'ethereum.eth' OR o.status NOT IN ('waiting','expired') THEN false
 ELSE EXISTS (
  SELECT 1 FROM huetix_m0.eth_delegated_fact f
  JOIN huetix_m0.eth_delegated_positive p
    ON (p.tx_id,p.trade_id,p.project_id,p.recipient_hex,p.raw)=(f.tx_id,f.trade_id,f.project_id,f.recipient_hex,f.raw)
  JOIN huetix_m0.eth_delegated_job j ON j.tx_id=f.tx_id AND j.state='positive'
  JOIN huetix_m0.eth_delegated_watch w ON w.enrollment_id=f.enrollment_id AND NOT w.held
  WHERE (f.trade_id,f.project_id,f.enrollment_id,f.recipient_hex,f.raw)=
        (o.trade_id,o.project_id,o.eth_delegated_enrollment_id,o.eth_recipient_hex,o.payable_raw)
    AND p.post_wei-p.pre_wei=f.raw
    AND f.block_number>greatest(o.eth_start_height,w.start_height)
    AND extract(epoch FROM o.created_at)<=f.block_time AND f.block_time<extract(epoch FROM o.expires_at)
    AND NOT EXISTS (SELECT 1 FROM huetix_m0.eth_delegated_disposition d WHERE d.tx_id=f.tx_id)
 ) END`

// GetBuyerByTrade keeps the existing gas-advice-only return contract.
func (s *EthereumStore) GetBuyerByTrade(ctx context.Context, tradeID string) (EthereumInvoice, bool, error) {
	v, buyer, err := s.GetBuyerProgressByTrade(ctx, tradeID)
	return v, buyer.Delegated, err
}

// GetBuyerProgressByTrade needs no provider calls or running observers.
func (s *EthereumStore) GetBuyerProgressByTrade(ctx context.Context, tradeID string) (EthereumInvoice, EthereumBuyerProgress, error) {
	var buyer EthereumBuyerProgress
	v, err := s.lookup(ctx, s.DB, "", tradeID, true, &buyer)
	if err != nil {
		return EthereumInvoice{}, EthereumBuyerProgress{}, err
	}
	return v, buyer, nil
}
func (s *EthereumStore) GetByProjectTrade(ctx context.Context, project, tradeID string) (EthereumInvoice, error) {
	if project == "" {
		return EthereumInvoice{}, ErrMissing
	}
	return s.lookup(ctx, s.DB, project, tradeID, true, nil)
}
func (s *EthereumStore) ListProject(ctx context.Context, project string, limit int, before *HistoryCursor) ([]EthereumInvoice, bool, error) {
	if project == "" || limit < 1 || limit > MaxHistoryPage || (before != nil && (before.CreatedAt.IsZero() || before.TradeID == "")) {
		return nil, false, ErrInvalid
	}
	var t *time.Time
	var id string
	if before != nil {
		t = &before.CreatedAt
		id = before.TradeID
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+s.columns()+`
FROM huetix_m0.orders o LEFT JOIN huetix_m0.payment_effects e ON (e.project_id,e.trade_id)=(o.project_id,o.trade_id)
WHERE o.eth_typed AND o.project_id=$1 AND ($2::timestamptz IS NULL OR (o.created_at,o.trade_id)<($2,$3))
ORDER BY o.created_at DESC,o.trade_id DESC LIMIT $4`, project, t, id, limit+1)
	if err != nil {
		return nil, false, ErrUnavailable
	}
	defer rows.Close()
	out := make([]EthereumInvoice, 0, limit+1)
	for rows.Next() {
		v, e := readEthereumInvoice(rows, nil)
		if e != nil {
			return nil, false, ErrUnavailable
		}
		out = append(out, v)
	}
	if rows.Err() != nil {
		return nil, false, ErrUnavailable
	}
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}

// sharedEthereumIdentity runs after the project lock and authority recheck.
// Only its own immutable USD row is eligible for replay.
func (s *EthereumStore) sharedEthereumIdentity(ctx context.Context, tx *sql.Tx, project, method string, intent Intent, price decimal.Decimal) (EthereumInvoice, error) {
	token, known := ethrail.Lookup(method)
	if !known {
		return EthereumInvoice{}, ErrInvalid
	}
	policy := token.AmountPolicy()
	trade, err := lockedRailUSDIdentity(ctx, tx, project, intent.ExternalOrderID, method, policy)
	if err != nil {
		return EthereumInvoice{}, err
	}
	prior, err := s.lookup(ctx, tx, project, intent.ExternalOrderID, false, nil)
	if err != nil || prior.TradeID != trade || prior.ProjectID != project || prior.ExternalOrderID != intent.ExternalOrderID ||
		prior.Method != method || prior.Policy != policy {
		return EthereumInvoice{}, ErrUnavailable
	}
	old, err := decimal.NewFromString(prior.PriceUSD)
	if err != nil {
		return EthereumInvoice{}, ErrUnavailable
	}
	if !old.Equal(price) {
		return EthereumInvoice{}, ErrIntentConflict
	}
	return prior, nil
}

func (s *EthereumStore) CreateAuthorized(ctx context.Context, project, method string, intent Intent,
	authorize func(context.Context, *sql.Tx, string) error) (EthereumInvoice, bool, error) {
	method = ethrail.Canonical(method)
	price, err := normalizePrice(intent.PriceUSD)
	_, known := ethrail.Lookup(method)
	if err != nil || !validExternalID(intent.ExternalOrderID) || project == "" || authorize == nil || !known {
		return EthereumInvoice{}, false, ErrInvalid
	}
	if s == nil || s.DB == nil {
		return EthereumInvoice{}, false, ErrUnavailable
	}
	// Phase one never fetches a quote for an already committed order or for
	// unauthenticated access. The second transaction repeats authorization and
	// the shared lookup because another rail may commit while the quote is fetched.
	v, _, err := s.ethCreateTx(ctx, project, method, intent, price, authorize, nil)
	if !errors.Is(err, ErrMissing) {
		return v, false, err
	}
	if s.Issuance == nil || !s.Issuance(method) || s.Quote == nil || s.Ready == nil {
		return EthereumInvoice{}, false, ErrPaymentNotReady
	}
	q, err := s.Quote(ctx, method)
	if err != nil {
		return EthereumInvoice{}, false, ErrPaymentNotReady
	}
	v, created, err := s.ethCreateTx(ctx, project, method, intent, price, authorize, &q)
	if !errors.Is(err, ErrCommitUnknown) {
		return v, created, err
	}
	// Fresh connection and the same authorized shared identity after ambiguous
	// COMMIT. Missing is not an instruction to create again in this request.
	saved, _, readErr := s.ethCreateTx(ctx, project, method, intent, price, authorize, nil)
	if readErr == nil {
		return saved, false, nil
	}
	return EthereumInvoice{}, false, ErrCommitUnknown
}

func (s *EthereumStore) ethCreateTx(ctx context.Context, project, method string, intent Intent, price decimal.Decimal,
	authorize func(context.Context, *sql.Tx, string) error, q *EthereumQuote) (EthereumInvoice, bool, error) {
	conn, err := s.DB.Conn(ctx)
	if err != nil {
		return EthereumInvoice{}, false, ErrUnavailable
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return EthereumInvoice{}, false, ErrUnavailable
	}
	defer tx.Rollback()
	var address sql.NullString
	var version sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT current_eth_recipient,eth_callback_version FROM huetix_m0.projects WHERE id=$1 FOR UPDATE`, project).Scan(&address, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return EthereumInvoice{}, false, ErrPaymentNotReady
	}
	if err != nil {
		return EthereumInvoice{}, false, ErrUnavailable
	}
	if err = authorize(ctx, tx, project); err != nil {
		return EthereumInvoice{}, false, err
	}
	prior, err := s.sharedEthereumIdentity(ctx, tx, project, method, intent, price)
	if !errors.Is(err, ErrMissing) || q == nil {
		return prior, false, err
	}
	if !address.Valid || !version.Valid || !s.Issuance(method) {
		return EthereumInvoice{}, false, ErrPaymentNotReady
	}
	if s.CheckIssue != nil {
		enabled, err := s.CheckIssue(ctx, tx, method)
		if err != nil {
			return EthereumInvoice{}, false, ErrUnavailable
		}
		if !enabled {
			return EthereumInvoice{}, false, ErrPaymentNotReady
		}
	}
	origin, err := url.Parse(s.CheckoutOrigin)
	if err != nil || origin.Scheme != "https" || origin.Host == "" || origin.User != nil ||
		(origin.Path != "" && origin.Path != "/") || origin.RawQuery != "" || origin.Fragment != "" {
		return EthereumInvoice{}, false, ErrPaymentNotReady
	}
	var route EthereumNativeRoute
	if method == ethrail.Native && s.Native && s.DelegatedSchema && s.NativeRoute != nil {
		var allowed bool
		route, allowed, err = s.NativeRoute(ctx, project, address.String)
		if err != nil {
			return EthereumInvoice{}, false, ErrUnavailable
		}
		if !allowed {
			return EthereumInvoice{}, false, ErrPaymentNotReady
		}
	}
	var display string
	var height int64
	var now time.Time
	if route.EnrollmentID != "" {
		display, err = readyDelegatedNativeTerms(ctx, tx, project, address.String, version.Int64, route)
		height = route.LatestHeight
	} else {
		err = tx.QueryRowContext(ctx, `
SELECT r.recipient_display,w.latest_height
FROM huetix_m0.eth_recipients r JOIN huetix_m0.eth_scan_watch w ON w.recipient_hex=r.recipient_hex AND w.method=$3
JOIN huetix_m0.callback_versions c ON c.project_id=r.project_id AND c.version=$4 AND c.eth_profile='epusdt-ethereum-v1'
JOIN huetix_m0.projects p ON p.id=r.project_id
JOIN huetix_m0.callback_versions live ON (live.project_id,live.version)=(p.id,p.callback_version)
 AND (live.destination,live.signing_key)=(c.destination,c.signing_key)
WHERE w.latest_height IS NOT NULL AND r.project_id=$1 AND r.recipient_hex=$2 FOR UPDATE OF w`, project, address.String, method, version.Int64).Scan(&display, &height)
	}
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, ErrPaymentNotReady) {
		return EthereumInvoice{}, false, ErrPaymentNotReady
	}
	if err != nil {
		return EthereumInvoice{}, false, ErrUnavailable
	}
	if err := tx.QueryRowContext(ctx, `SELECT date_trunc('second',clock_timestamp())`).Scan(&now); err != nil {
		return EthereumInvoice{}, false, ErrUnavailable
	}
	ok := true
	if route.EnrollmentID == "" {
		ok, err = s.Ready(ctx, tx, method, address.String, now)
		if err != nil {
			return EthereumInvoice{}, false, ErrUnavailable
		}
	}
	if !ok || !ethQuoteFresh(method, *q, now) {
		return EthereumInvoice{}, false, ErrPaymentNotReady
	}
	token, known := ethrail.Lookup(method)
	if !known {
		return EthereumInvoice{}, false, ErrInvalid
	}
	digits := token.OfferDigits()
	bc, err := fixedOfferUnits(intent.PriceUSD, q.Rate, digits)
	if err != nil {
		return EthereumInvoice{}, false, ErrPaymentNotReady
	}
	base := decimal.NewFromBigInt(bc, -digits)
	if _, err = tx.ExecContext(ctx, `DELETE FROM huetix_m0.eth_amount_reservations WHERE method=$1 AND recipient_hex=$2 AND reserved_until<=$3`,
		method, address.String, now); err != nil {
		return EthereumInvoice{}, false, ErrUnavailable
	}
	max := maxRaw
	var k int64
	err = tx.QueryRowContext(ctx, `
SELECT candidate.k FROM generate_series(0,100) AS candidate(k)
CROSS JOIN LATERAL (SELECT ($4::text::numeric+candidate.k*$6::text::numeric)*$7::text::numeric AS raw) offer
WHERE offer.raw<=$5::text::numeric AND NOT EXISTS(
 SELECT 1 FROM huetix_m0.eth_amount_reservations r WHERE (r.method,r.recipient_hex,r.payable_raw)=($1,$2,offer.raw))
 AND NOT EXISTS(SELECT 1 FROM huetix_m0.orders o WHERE o.eth_typed AND o.method=$1 AND o.eth_recipient_hex=$2
  AND o.payable_raw=offer.raw AND o.expires_at+interval '30 minutes'>$3)
ORDER BY candidate.k LIMIT 1`, method, address.String, now, base.StringFixed(digits), max, decimal.New(1, -digits).String(), strconv.FormatInt(token.OfferScale(), 10)).Scan(&k)
	if errors.Is(err, sql.ErrNoRows) {
		return EthereumInvoice{}, false, ErrAmountCapacity
	}
	if err != nil {
		return EthereumInvoice{}, false, ErrUnavailable
	}
	rawValue := new(big.Int).Add(bc, big.NewInt(k))
	rawValue.Mul(rawValue, big.NewInt(token.StepRaw()))
	if k < 0 || k > 100 || rawValue.Sign() <= 0 || rawValue.BitLen() > 256 {
		return EthereumInvoice{}, false, ErrAmountCapacity
	}
	raw := rawValue.String()
	adjust := decimal.New(k, -digits)
	id := randomTradeID()
	v := EthereumInvoice{ProjectID: project, ExternalOrderID: intent.ExternalOrderID, TradeID: id, Method: method, Network: ethrail.Network,
		Recipient: display, RecipientHex: address.String, PriceUSD: price.StringFixed(2), Rate: q.Rate, Base: base.StringFixed(digits),
		Adjustment: adjust.StringFixed(digits), Amount: base.Add(adjust).StringFixed(digits), Raw: raw, Policy: token.AmountPolicy(), QuoteSource: q.SourceVersion,
		Status: "waiting", PaymentURL: strings.TrimSuffix(s.CheckoutOrigin, "/") + "/pay/checkout/" + id,
		CreatedAt: now.UTC(), ExpiresAt: now.UTC().Add(invoiceTTL), QuoteAt: q.ObservedAt.UTC().Truncate(time.Microsecond)}
	v.TokenContract = token.Contract
	const insertTerms = `INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,method,payable_raw,price_usd,amount_policy,
quote_source_version,quote_observed_at,payment_url,callback_version,created_at,expires_at,status,
eth_recipient_hex,eth_recipient_display,eth_start_height,eth_rate,eth_base,eth_adjustment,eth_amount,eth_callback_profile`
	const insertValues = `)
VALUES($1,$2,$3,$4,$5::text::numeric,$6::text::numeric,$7,$8,$9,$10,$11,$12,$13,'waiting',
$14,$15,$16,$17::text::numeric,$18::text::numeric,$19::text::numeric,$20::text::numeric,'epusdt-ethereum-v1'`
	qInsert := insertTerms + insertValues + ")"
	args := []any{id, project, intent.ExternalOrderID, method, v.Raw, v.PriceUSD, v.Policy, v.QuoteSource, v.QuoteAt, v.PaymentURL, version.Int64, v.CreatedAt, v.ExpiresAt,
		v.RecipientHex, v.Recipient, height, v.Rate, v.Base, v.Adjustment, v.Amount}
	if route.EnrollmentID != "" {
		qInsert = insertTerms + ",eth_delegated_enrollment_id" + insertValues + ",$21)"
		args = append(args, route.EnrollmentID)
	}
	_, err = tx.ExecContext(ctx, qInsert, args...)
	if err != nil {
		return EthereumInvoice{}, false, ErrUnavailable
	}
	if route.EnrollmentID != "" {
		if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.eth_delegated_order(trade_id,project_id,recipient_hex,raw,enrollment_id)
VALUES($1,$2,$3,$4::text::numeric,$5)`, id, project, v.RecipientHex, v.Raw, route.EnrollmentID); err != nil {
			return EthereumInvoice{}, false, ErrUnavailable
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.eth_amount_reservations(method,recipient_hex,payable_raw,project_id,trade_id,expires_at,reserved_until)
VALUES($1,$2,$3::text::numeric,$4,$5,$6,$6::timestamptz+interval '30 minutes')`, method, v.RecipientHex, v.Raw, project, id, v.ExpiresAt); err != nil {
		return EthereumInvoice{}, false, ErrUnavailable
	}
	if route.EnrollmentID != "" {
		// A qualification may expire while the transaction waits on the
		// watch or a reservation. Do not publish terms from a revoked view.
		current, allowed, err := s.NativeRoute(ctx, project, address.String)
		if err != nil {
			return EthereumInvoice{}, false, ErrUnavailable
		}
		if !allowed || current != route {
			return EthereumInvoice{}, false, ErrPaymentNotReady
		}
	}

	if err = tx.Commit(); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return EthereumInvoice{}, false, ErrCommitUnknown
	}
	return v, true, nil
}

func ethQuoteFresh(method string, q EthereumQuote, now time.Time) bool {
	token, ok := ethrail.Lookup(method)
	return ok && token.QuoteFresh(q.SourceVersion, q.ObservedAt, now)
}
