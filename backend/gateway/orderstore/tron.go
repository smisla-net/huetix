package orderstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/tronrail"
	"github.com/shopspring/decimal"
)

type TRONInvoice struct {
	ProjectID, ExternalOrderID, TradeID, Method, Network, TokenContract string
	Recipient, RecipientHex, PriceUSD, Rate, Base, Adjustment, Amount   string
	Raw, Policy, QuoteSource, Status, PaymentURL, TxID                  string
	CreatedAt, ExpiresAt, QuoteAt                                       time.Time
}

type TRONQuote struct {
	Rate, SourceVersion string
	ObservedAt          time.Time
}

// TRONStore persists in the shared orders namespace. Its readiness/registration
// callbacks are wired by the normal runtime, never by an HTTP request.
type TRONStore struct {
	DB             *sql.DB
	CheckoutOrigin string
	Issuance       func(method string) bool
	Quote          func(ctx context.Context, method string) (TRONQuote, error)
	Ready          func(ctx context.Context, tx *sql.Tx, method, recipient string, now time.Time) (bool, error)
	RegisterWindow func(ctx context.Context, tx *sql.Tx, method, recipient, tradeID string, createdMS, expiresMS int64) error
}

const tronInvoiceColumns = `
o.project_id,o.external_order_id,o.trade_id,o.method,o.tron_recipient_base58,o.tron_recipient_hex,
o.price_usd::text,o.tron_rate::text,o.tron_base::text,o.tron_adjustment::text,o.tron_amount::text,
trunc(o.payable_raw)::text,o.amount_policy,o.quote_source_version,` + effectiveOrderStatus + `,o.payment_url,
coalesce(e.tron_tx_id,''),o.created_at,o.expires_at,o.quote_observed_at`

type tronRowScanner interface{ Scan(...any) error }

func readTRONInvoice(row tronRowScanner) (TRONInvoice, error) {
	var v TRONInvoice
	err := row.Scan(&v.ProjectID, &v.ExternalOrderID, &v.TradeID, &v.Method, &v.Recipient, &v.RecipientHex,
		&v.PriceUSD, &v.Rate, &v.Base, &v.Adjustment, &v.Amount, &v.Raw, &v.Policy, &v.QuoteSource, &v.Status,
		&v.PaymentURL, &v.TxID, &v.CreatedAt, &v.ExpiresAt, &v.QuoteAt)
	if err != nil {
		return TRONInvoice{}, err
	}
	v.Network = tronrail.Network
	if v.Method == tronrail.USDT {
		v.TokenContract = tronrail.USDTContract
	}
	if v.Status == "paid" && v.TxID == "" {
		return TRONInvoice{}, ErrUnavailable
	}
	return v, nil
}

func (s *TRONStore) lookup(ctx context.Context, db queryer, project, key string, trade bool) (TRONInvoice, error) {
	if project == "" && !trade {
		return TRONInvoice{}, ErrMissing
	}
	v, err := readTRONInvoice(db.QueryRowContext(ctx, `SELECT `+tronInvoiceColumns+`
FROM huetix_m0.orders o LEFT JOIN huetix_m0.payment_effects e ON (e.project_id,e.trade_id)=(o.project_id,o.trade_id)
WHERE o.tron_typed AND ($1='' OR o.project_id=$1)
 AND (CASE WHEN $3 THEN o.trade_id ELSE o.external_order_id END)=$2`, project, key, trade))
	if errors.Is(err, sql.ErrNoRows) {
		return TRONInvoice{}, ErrMissing
	}
	if err != nil {
		return TRONInvoice{}, ErrUnavailable
	}
	return v, nil
}

func (s *TRONStore) Get(ctx context.Context, project, externalID string) (TRONInvoice, error) {
	return s.lookup(ctx, s.DB, project, externalID, false)
}
func (s *TRONStore) GetByTrade(ctx context.Context, tradeID string) (TRONInvoice, error) {
	return s.lookup(ctx, s.DB, "", tradeID, true)
}
func (s *TRONStore) GetByProjectTrade(ctx context.Context, project, tradeID string) (TRONInvoice, error) {
	if project == "" {
		return TRONInvoice{}, ErrMissing
	}
	return s.lookup(ctx, s.DB, project, tradeID, true)
}
func (s *TRONStore) ListProject(ctx context.Context, project string, limit int, before *HistoryCursor) ([]TRONInvoice, bool, error) {
	if project == "" || limit < 1 || limit > MaxHistoryPage || (before != nil && (before.CreatedAt.IsZero() || before.TradeID == "")) {
		return nil, false, ErrInvalid
	}
	var t *time.Time
	var id string
	if before != nil {
		t = &before.CreatedAt
		id = before.TradeID
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+tronInvoiceColumns+`
FROM huetix_m0.orders o LEFT JOIN huetix_m0.payment_effects e ON (e.project_id,e.trade_id)=(o.project_id,o.trade_id)
WHERE o.tron_typed AND o.project_id=$1 AND ($2::timestamptz IS NULL OR (o.created_at,o.trade_id)<($2,$3))
ORDER BY o.created_at DESC,o.trade_id DESC LIMIT $4`, project, t, id, limit+1)
	if err != nil {
		return nil, false, ErrUnavailable
	}
	defer rows.Close()
	out := make([]TRONInvoice, 0, limit+1)
	for rows.Next() {
		v, e := readTRONInvoice(rows)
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

// sharedTRONIdentity runs after the project lock and authority recheck.
// Only its own immutable USD row is eligible for replay.
func (s *TRONStore) sharedTRONIdentity(ctx context.Context, tx *sql.Tx, project, method string, intent Intent, price decimal.Decimal) (TRONInvoice, error) {
	policy := TRONAmountPolicy
	trade, err := lockedRailUSDIdentity(ctx, tx, project, intent.ExternalOrderID, method, policy)
	if err != nil {
		return TRONInvoice{}, err
	}
	prior, err := s.lookup(ctx, tx, project, intent.ExternalOrderID, false)
	if err != nil || prior.TradeID != trade || prior.ProjectID != project || prior.ExternalOrderID != intent.ExternalOrderID ||
		prior.Method != method || prior.Policy != policy {
		return TRONInvoice{}, ErrUnavailable
	}
	old, err := decimal.NewFromString(prior.PriceUSD)
	if err != nil {
		return TRONInvoice{}, ErrUnavailable
	}
	if !old.Equal(price) {
		return TRONInvoice{}, ErrIntentConflict
	}
	return prior, nil
}

func (s *TRONStore) CreateAuthorized(ctx context.Context, project, method string, intent Intent,
	authorize func(context.Context, *sql.Tx, string) error) (TRONInvoice, bool, error) {
	price, err := normalizePrice(intent.PriceUSD)
	if err != nil || !validExternalID(intent.ExternalOrderID) || project == "" || authorize == nil || (method != tronrail.USDT && method != tronrail.TRX) {
		return TRONInvoice{}, false, ErrInvalid
	}
	if s == nil || s.DB == nil {
		return TRONInvoice{}, false, ErrUnavailable
	}
	// Phase one never fetches a quote for an already committed order or for
	// unauthenticated access. The second transaction repeats authorization and
	// the shared lookup because another rail may commit while the quote is fetched.
	v, _, err := s.tronCreateTx(ctx, project, method, intent, price, authorize, nil)
	if !errors.Is(err, ErrMissing) {
		return v, false, err
	}
	if s.Issuance == nil || !s.Issuance(method) || s.Quote == nil || s.Ready == nil || s.RegisterWindow == nil {
		return TRONInvoice{}, false, ErrPaymentNotReady
	}
	q, err := s.Quote(ctx, method)
	if err != nil {
		return TRONInvoice{}, false, ErrPaymentNotReady
	}
	v, created, err := s.tronCreateTx(ctx, project, method, intent, price, authorize, &q)
	if !errors.Is(err, ErrCommitUnknown) {
		return v, created, err
	}
	// Fresh connection and the same authorized shared identity after ambiguous
	// COMMIT. Missing is not an instruction to create again in this request.
	saved, _, readErr := s.tronCreateTx(ctx, project, method, intent, price, authorize, nil)
	if readErr == nil {
		return saved, false, nil
	}
	return TRONInvoice{}, false, ErrCommitUnknown
}

func (s *TRONStore) tronCreateTx(ctx context.Context, project, method string, intent Intent, price decimal.Decimal,
	authorize func(context.Context, *sql.Tx, string) error, q *TRONQuote) (TRONInvoice, bool, error) {
	conn, err := s.DB.Conn(ctx)
	if err != nil {
		return TRONInvoice{}, false, ErrUnavailable
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return TRONInvoice{}, false, ErrUnavailable
	}
	defer tx.Rollback()
	var address sql.NullString
	var version sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT current_tron_recipient,tron_callback_version FROM huetix_m0.projects WHERE id=$1 FOR UPDATE`, project).Scan(&address, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return TRONInvoice{}, false, ErrPaymentNotReady
	}
	if err != nil {
		return TRONInvoice{}, false, ErrUnavailable
	}
	if err = authorize(ctx, tx, project); err != nil {
		return TRONInvoice{}, false, err
	}
	prior, err := s.sharedTRONIdentity(ctx, tx, project, method, intent, price)
	if !errors.Is(err, ErrMissing) || q == nil {
		return prior, false, err
	}
	if !address.Valid || !version.Valid || !s.Issuance(method) {
		return TRONInvoice{}, false, ErrPaymentNotReady
	}
	origin, err := url.Parse(s.CheckoutOrigin)
	if err != nil || origin.Scheme != "https" || origin.Host == "" || origin.User != nil ||
		(origin.Path != "" && origin.Path != "/") || origin.RawQuery != "" || origin.Fragment != "" {
		return TRONInvoice{}, false, ErrPaymentNotReady
	}
	var base58 string
	var height int64
	var now time.Time
	err = tx.QueryRowContext(ctx, `
SELECT r.recipient_base58,w.start_height
FROM huetix_m0.tron_recipients r JOIN huetix_m0.tron_scan_watch w ON w.recipient_hex=r.recipient_hex AND w.method=$3
JOIN huetix_m0.callback_versions c ON c.project_id=r.project_id AND c.version=$4 AND c.tron_profile='epusdt-tron-amount-v1'
JOIN huetix_m0.projects p ON p.id=r.project_id
JOIN huetix_m0.callback_versions live ON (live.project_id,live.version)=(p.id,p.callback_version)
 AND (live.destination,live.signing_key)=(c.destination,c.signing_key)
WHERE r.project_id=$1 AND r.recipient_hex=$2 FOR UPDATE OF w`, project, address.String, method, version.Int64).Scan(&base58, &height)
	if errors.Is(err, sql.ErrNoRows) {
		return TRONInvoice{}, false, ErrPaymentNotReady
	}
	if err != nil {
		return TRONInvoice{}, false, ErrUnavailable
	}
	if err := tx.QueryRowContext(ctx, `SELECT date_trunc('milliseconds',clock_timestamp())`).Scan(&now); err != nil {
		return TRONInvoice{}, false, ErrUnavailable
	}
	ok, err := s.Ready(ctx, tx, method, address.String, now)
	if err != nil {
		return TRONInvoice{}, false, ErrUnavailable
	}
	if !ok || !tronQuoteFresh(method, *q, now) {
		return TRONInvoice{}, false, ErrPaymentNotReady
	}
	bc, err := TRONBaseCents(intent.PriceUSD, q.Rate)
	if err != nil {
		return TRONInvoice{}, false, ErrPaymentNotReady
	}
	base := decimal.NewFromBigInt(bc, -2)
	if _, err = tx.ExecContext(ctx, `DELETE FROM huetix_m0.tron_amount_reservations WHERE method=$1 AND recipient_hex=$2 AND expires_at<=$3`,
		method, address.String, now); err != nil {
		return TRONInvoice{}, false, ErrUnavailable
	}
	max := maxRaw
	if method == tronrail.TRX {
		max = "9223372036854775807"
	}
	var k int64
	err = tx.QueryRowContext(ctx, `
SELECT candidate.k FROM generate_series(0,100) AS candidate(k)
CROSS JOIN LATERAL (SELECT ($4::text::numeric+candidate.k*0.01)*1000000 AS raw) offer
WHERE offer.raw<=$5::text::numeric AND NOT EXISTS(
 SELECT 1 FROM huetix_m0.tron_amount_reservations r WHERE (r.method,r.recipient_hex,r.payable_raw)=($1,$2,offer.raw))
 AND NOT EXISTS(SELECT 1 FROM huetix_m0.orders o WHERE o.tron_typed AND o.method=$1 AND o.tron_recipient_hex=$2
  AND o.payable_raw=offer.raw AND o.expires_at>$3)
ORDER BY candidate.k LIMIT 1`, method, address.String, now, base.StringFixed(2), max).Scan(&k)
	if errors.Is(err, sql.ErrNoRows) {
		return TRONInvoice{}, false, ErrAmountCapacity
	}
	if err != nil {
		return TRONInvoice{}, false, ErrUnavailable
	}
	raw, err := TRONPayableRaw(method, bc, k)
	if err != nil {
		return TRONInvoice{}, false, err
	}
	adjust := decimal.New(k, -2)
	id := randomTradeID()
	v := TRONInvoice{ProjectID: project, ExternalOrderID: intent.ExternalOrderID, TradeID: id, Method: method, Network: tronrail.Network,
		Recipient: base58, RecipientHex: address.String, PriceUSD: price.StringFixed(2), Rate: q.Rate, Base: base.StringFixed(2),
		Adjustment: adjust.StringFixed(2), Amount: base.Add(adjust).StringFixed(2), Raw: raw, Policy: TRONAmountPolicy, QuoteSource: q.SourceVersion,
		Status: "waiting", PaymentURL: strings.TrimSuffix(s.CheckoutOrigin, "/") + "/pay/checkout/" + id,
		CreatedAt: now.UTC(), ExpiresAt: now.UTC().Add(invoiceTTL), QuoteAt: q.ObservedAt.UTC().Truncate(time.Microsecond)}
	if method == tronrail.USDT {
		v.TokenContract = tronrail.USDTContract
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,method,payable_raw,price_usd,amount_policy,
quote_source_version,quote_observed_at,payment_url,callback_version,created_at,expires_at,status,
tron_recipient_hex,tron_recipient_base58,tron_start_height,tron_rate,tron_base,tron_adjustment,tron_amount,tron_callback_profile)
VALUES($1,$2,$3,$4,$5::text::numeric,$6::text::numeric,$7,$8,$9,$10,$11,$12,$13,'waiting',
$14,$15,$16,$17::text::numeric,$18::text::numeric,$19::text::numeric,$20::text::numeric,'epusdt-tron-amount-v1')`,
		id, project, intent.ExternalOrderID, method, v.Raw, v.PriceUSD, v.Policy, v.QuoteSource, v.QuoteAt, v.PaymentURL, version.Int64, v.CreatedAt, v.ExpiresAt,
		v.RecipientHex, v.Recipient, height, v.Rate, v.Base, v.Adjustment, v.Amount)
	if err != nil {
		return TRONInvoice{}, false, ErrUnavailable
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.tron_amount_reservations(method,recipient_hex,payable_raw,project_id,trade_id,expires_at)
VALUES($1,$2,$3::text::numeric,$4,$5,$6)`, method, v.RecipientHex, v.Raw, project, id, v.ExpiresAt); err != nil {
		return TRONInvoice{}, false, ErrUnavailable
	}
	if err = s.RegisterWindow(ctx, tx, method, v.RecipientHex, id, v.CreatedAt.UnixMilli(), v.ExpiresAt.UnixMilli()); err != nil {
		return TRONInvoice{}, false, ErrUnavailable
	}
	if err = tx.Commit(); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return TRONInvoice{}, false, ErrCommitUnknown
	}
	return v, true, nil
}

func tronQuoteFresh(method string, q TRONQuote, now time.Time) bool {
	// Exact provider version check is done at the runtime quote boundary.
	maxAge := 5 * time.Minute
	if method == tronrail.TRX {
		maxAge = time.Minute
		if q.SourceVersion != "kraken-spot-trx-usd-trade-v1" {
			return false
		}
	}
	return q.SourceVersion != "" && !q.ObservedAt.IsZero() && !q.ObservedAt.After(now.Add(5*time.Second)) && !q.ObservedAt.Before(now.Add(-maxAge))
}
