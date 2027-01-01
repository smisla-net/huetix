package orderstore

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/shopspring/decimal"
)

const defaultBSCAllocationStep = 100

// findAdjustment checks active immutable order windows as well as the
// reservation table. An explicitly imported historical order can own a
// matching amount without a reservation row. Status never releases a slot.
const findAdjustment = `
SELECT candidate.k
FROM generate_series(0, $7::integer) AS candidate(k)
CROSS JOIN LATERAL (
    SELECT (($5::text)::numeric + candidate.k * 0.01) * 1000000000000000000 AS payable_raw
) AS offer
WHERE offer.payable_raw <= ($6::text)::numeric
  AND NOT EXISTS (
    SELECT 1 FROM huetix_m0.amount_reservations r
    WHERE r.chain_id = $1 AND r.token_contract = $2 AND r.recipient = $3 AND r.payable_raw = offer.payable_raw
  )
  AND NOT EXISTS (
    SELECT 1 FROM huetix_m0.orders o
    WHERE o.chain_id = $1 AND o.token_contract = $2 AND o.recipient = $3
      AND o.payable_raw = offer.payable_raw AND o.expires_at > $4
  )
ORDER BY candidate.k
LIMIT 1`

const bscAllocationReadyAtInsert = `WHERE EXISTS (
    SELECT 1
    FROM huetix_m0.recipients r JOIN huetix_m0.scan_cursors c ON c.recipient = r.address
    WHERE r.project_id = $2 AND r.address = $6 AND r.start_height = $17
      AND c.checked AND NOT c.incident AND c.last_error IS NULL
)`

const insertOrder = `
INSERT INTO huetix_m0.orders (
    trade_id, project_id, external_order_id, chain_id, token_contract, recipient, payable_raw,
    price_usd, rate_usd_per_usdt, base_usdt, adjustment_usdt, payable_usdt, amount_policy,
    quote_source_version, quote_observed_at, payment_url, start_height, callback_version,
    created_at, expires_at, status
)
SELECT $1, $2, $3, $4, $5, $6, ($7::text)::numeric, ($8::text)::numeric, ($9::text)::numeric,
       ($10::text)::numeric, ($11::text)::numeric, ($12::text)::numeric, $13, $14, $15, $16,
       $17, $18, $19, $20, $21
` + bscAllocationReadyAtInsert

func (s *Store) allocate(ctx context.Context, projectID, externalID string, price, base decimal.Decimal,
	quote Quote, checkoutOrigin, expectedRecipient string, maxStep int64,
	authorize func(context.Context, *sql.Tx, string) error) (Order, bool, error) {
	// The final INSERT must see readiness changes committed while this
	// request waited for the project or recipient lock, even if the
	// connection default is REPEATABLE READ.
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Order{}, false, ErrUnavailable
	}
	defer tx.Rollback()

	// Same lock order as project configuration. All new issuers and any
	// import of active legacy windows use the project and recipient locks.
	address, callbackVersion, err := lockBSCAllocationProject(ctx, tx, projectID)
	if err != nil {
		return Order{}, false, err
	}
	if authorize != nil {
		if err := authorize(ctx, tx, projectID); err != nil {
			return Order{}, false, err
		}
	}
	// A competing issuer can commit while we fetch readiness and a quote.
	prior, err := matchLockedBSCUSDIntent(ctx, tx, projectID, externalID, price)
	if !errors.Is(err, ErrMissing) {
		return prior, false, err
	}
	if s.checkIssue != nil {
		if err := s.checkIssue(ctx, tx, projectID); err != nil {
			return Order{}, false, err
		}
	}
	// Ready was checked for this address immediately before opening the
	// transaction. Check that the locked selection is still the same.
	if !address.Valid || address.String != expectedRecipient || !callbackVersion.Valid {
		return Order{}, false, ErrPaymentNotReady
	}
	startHeight, err := lockBSCAllocationRecipient(ctx, tx, projectID, address.String)
	if err != nil {
		return Order{}, false, err
	}
	var createdAt time.Time
	if err := tx.QueryRowContext(ctx, `SELECT date_trunc('second', clock_timestamp())`).Scan(&createdAt); err != nil {
		return Order{}, false, ErrUnavailable
	}
	createdAt = createdAt.UTC()
	cents, err := selectBSCAllocationStepUpTo(ctx, tx, address.String, createdAt, base.StringFixed(2), maxStep)
	if err != nil {
		return Order{}, false, err
	}
	adjustment := decimal.New(cents, -2)
	payable := base.Add(adjustment)
	o := Order{
		TradeID: randomTradeID(), ProjectID: projectID, ExternalOrderID: externalID, Recipient: address.String,
		ChainID: ChainID, TokenContract: TokenContract, PayableRaw: payable.Shift(18).StringFixed(0),
		PriceUSD: price.StringFixed(2), RateUSDPerUSDT: quote.RateUSDPerUSDT,
		BaseUSDT: base.StringFixed(2), AdjustmentUSDT: adjustment.StringFixed(2), PayableUSDT: payable.StringFixed(2),
		AmountPolicy: AmountPolicy, QuoteSourceVersion: quote.SourceVersion,
		QuoteObservedAt: quote.ObservedAt.UTC().Truncate(time.Microsecond),
		StartHeight:     startHeight, CallbackVersion: callbackVersion.Int64, CreatedAt: createdAt,
		ExpiresAt: createdAt.Add(invoiceTTL), Status: "waiting",
	}
	o.PaymentURL = checkoutOrigin + "/pay/checkout/" + o.TradeID
	// Check durable readiness at the INSERT statement snapshot. Do not
	// lock the cursor after the recipient: scanner and settlement take
	// cursor -> inbox and inbox -> recipient, respectively. This does not
	// certify the provider after this snapshot or replace initial Ready.
	result, err := tx.ExecContext(ctx, insertOrder, o.TradeID, o.ProjectID, o.ExternalOrderID, o.ChainID, o.TokenContract,
		o.Recipient, o.PayableRaw, o.PriceUSD, o.RateUSDPerUSDT, o.BaseUSDT, o.AdjustmentUSDT, o.PayableUSDT,
		o.AmountPolicy, o.QuoteSourceVersion, o.QuoteObservedAt, o.PaymentURL, o.StartHeight, o.CallbackVersion,
		o.CreatedAt, o.ExpiresAt, o.Status)
	if err != nil {
		return Order{}, false, ErrUnavailable
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return Order{}, false, ErrUnavailable
	}
	if inserted == 0 {
		// Roll back the whole allocation, including any expiry cleanup.
		return Order{}, false, ErrPaymentNotReady
	}
	if inserted != 1 {
		return Order{}, false, ErrUnavailable
	}
	if err := reserveBSCAllocation(ctx, tx, o.Recipient, o.PayableRaw, o.TradeID, o.ExpiresAt); err != nil {
		return Order{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Order{}, false, ErrCommitUnknown
	}
	return o, true, nil
}

// Stock and tagged BSC allocations share the existing project -> recipient
// locking, stock amount selection and one reservation. Authorization and
// identity adjudication stay in the caller under the project lock.
func lockBSCAllocationProject(ctx context.Context, tx *sql.Tx, projectID string) (sql.NullString, sql.NullInt64, error) {
	var address sql.NullString
	var callbackVersion sql.NullInt64
	err := tx.QueryRowContext(ctx, `
SELECT current_address, callback_version FROM huetix_m0.projects WHERE id = $1 FOR UPDATE
`, projectID).Scan(&address, &callbackVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return address, callbackVersion, ErrPaymentNotReady
	}
	if err != nil {
		return address, callbackVersion, ErrUnavailable
	}
	return address, callbackVersion, nil
}

func lockBSCAllocationRecipient(ctx context.Context, tx *sql.Tx, projectID, address string) (int64, error) {
	var startHeight sql.NullInt64
	err := tx.QueryRowContext(ctx, `
SELECT start_height FROM huetix_m0.recipients WHERE address = $1 AND project_id = $2 FOR UPDATE
`, address, projectID).Scan(&startHeight)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !startHeight.Valid) {
		return 0, ErrPaymentNotReady
	}
	if err != nil {
		return 0, ErrUnavailable
	}
	return startHeight.Int64, nil
}

func selectBSCAllocationStep(ctx context.Context, tx *sql.Tx, address string, createdAt time.Time, base string) (int64, error) {
	return selectBSCAllocationStepUpTo(ctx, tx, address, createdAt, base, defaultBSCAllocationStep)
}

func selectBSCAllocationStepUpTo(ctx context.Context, tx *sql.Tx, address string, createdAt time.Time, base string, maxStep int64) (int64, error) {
	if _, err := tx.ExecContext(ctx, `
DELETE FROM huetix_m0.amount_reservations
WHERE chain_id = $1 AND token_contract = $2 AND recipient = $3 AND expires_at <= $4
`, ChainID, TokenContract, address, createdAt); err != nil {
		return 0, ErrUnavailable
	}
	var cents int64
	err := tx.QueryRowContext(ctx, findAdjustment, ChainID, TokenContract, address, createdAt,
		base, maxRaw, maxStep).Scan(&cents)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrAmountCapacity
	}
	if err != nil {
		return 0, ErrUnavailable
	}
	return cents, nil
}

func reserveBSCAllocation(ctx context.Context, tx *sql.Tx, recipient, raw, trade string, expires time.Time) error {
	if _, err := tx.ExecContext(ctx, `
INSERT INTO huetix_m0.amount_reservations (chain_id, token_contract, recipient, payable_raw, trade_id, expires_at)
VALUES ($1, $2, $3, ($4::text)::numeric, $5, $6)
`, ChainID, TokenContract, recipient, raw, trade, expires); err != nil {
		return ErrUnavailable
	}
	return nil
}
