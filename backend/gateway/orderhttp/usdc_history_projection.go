package orderhttp

import (
	"context"
	"database/sql"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

// runtimeHistory reads a single keyset page with the supported method/asset
// filter in the inner query, so unrecognized rails cannot consume page slots.
// Caller owns the existing owner authorization both before and after the read.
func (h *Handler) runtimeHistory(ctx context.Context, project string, limit int, cursor *orderstore.HistoryCursor) ([]any, *orderstore.HistoryCursor, error) {
	if h.config.USDC == nil || h.config.USDC.Reader.DB == nil {
		return nil, nil, orderstore.ErrUnavailable
	}
	if !projectPattern.MatchString(project) || limit < 1 || limit > orderstore.MaxHistoryPage ||
		(cursor != nil && (cursor.CreatedAt.IsZero() || !validTradeID(cursor.TradeID))) {
		return nil, nil, orderstore.ErrInvalid
	}
	db := h.config.USDC.Reader.DB
	// Only the explicitly tagged, marked read adapter supplies this optional
	// shape. Normal store / old schemas keep the old query without a new tx.
	if mixed, ok := h.config.Store.(interface {
		WithFixedFiatLabLegacyHistoryPage(context.Context, *sql.DB, string, int, *orderstore.HistoryCursor, bool, bool, func(*sql.Tx, []string) error) error
	}); ok {
		var items []any
		var next *orderstore.HistoryCursor
		err := mixed.WithFixedFiatLabLegacyHistoryPage(ctx, db, project, limit+1, cursor, true, h.config.USDC.LegacyTON,
			func(tx *sql.Tx, ids []string) error {
				var err error
				items, next, err = h.runtimeHistoryRows(ctx, tx, project, limit, cursor, ids)
				if err != nil {
					return err
				}
				return nil
			})
		if err != nil {
			return nil, nil, err
		}
		return items, next, nil
	}
	return h.runtimeHistoryRows(ctx, db, project, limit, cursor, nil)
}

func (h *Handler) runtimeHistoryRows(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, project string, limit int, cursor *orderstore.HistoryCursor, selected []string) ([]any, *orderstore.HistoryCursor, error) {
	var at *time.Time
	var tradeID string
	if cursor != nil {
		at, tradeID = &cursor.CreatedAt, cursor.TradeID
	}

	args := []any{project, at, tradeID, limit + 1, orderstore.ChainID, orderstore.TokenContract,
		usdcstore.Method, usdcstore.Contract, orderstore.TONNativeMethod, orderstore.TONUSDTMethod, h.config.USDC.LegacyTON}
	selection := ""
	if selected != nil {
		selection = " AND trade_id = ANY($12::text[])"
		args = append(args, selected)
	}
	rows, err := q.QueryContext(ctx, `
SELECT p.trade_id, p.project_id, p.external_order_id, p.method, p.chain_id, coalesce(p.token_contract,''),
       coalesce(p.recipient,''), p.price_usd::text, coalesce(p.payable_usdt::text,''),
       p.payment_url, p.pay_state, p.created_at, p.expires_at, trunc(p.payable_raw)::text,
       p.ton_owner_raw, p.ton_friendly, p.ton_payable_amount::text, p.ton_memo,
       p.usdc_rate_usd_per_asset::text, p.usdc_base_amount::text, p.usdc_adjustment_amount::text,
       p.usdc_payable_amount::text, p.amount_policy, p.usdc_callback_profile,
       p.quote_source_version, p.quote_observed_at, p.start_height, p.callback_version,
       CASE
         WHEN p.pay_state <> 'paid' THEN 'not_started'
         WHEN o.event_id IS NULL THEN 'unavailable'
         WHEN d.state IS NULL OR d.state IN ('pending','sending') THEN 'pending'
         WHEN d.state = 'retry' THEN 'retry'
         WHEN d.state = 'delivered' THEN 'acknowledged'
         ELSE 'unavailable'
       END
FROM (
  SELECT *, CASE WHEN status='waiting' AND expires_at<=clock_timestamp() THEN 'expired' ELSE status END AS pay_state
  FROM huetix_m0.orders
  WHERE project_id=$1
    AND (
      (chain_id=$5 AND ((method='usdt.bep20' AND token_contract=$6 AND price_usd IS NOT NULL)
          OR (method=$7 AND token_contract=$8)))
      OR ($11::boolean AND method IN ($9,$10) AND chain_id IS NULL AND token_contract IS NULL)
    )
    AND ($2::timestamptz IS NULL OR (created_at,trade_id)<($2,$3::text))`+selection+`
  ORDER BY created_at DESC,trade_id DESC LIMIT $4
) p
LEFT JOIN huetix_m0.callback_outbox o
  ON p.pay_state='paid' AND o.project_id=p.project_id AND o.trade_id=p.trade_id
LEFT JOIN huetix_m0.callback_delivery d ON d.event_id=o.event_id
ORDER BY p.created_at DESC,p.trade_id DESC`, args...)
	if err != nil {
		return nil, nil, orderstore.ErrUnavailable
	}
	defer rows.Close()

	items := make([]any, 0, limit)
	var last orderstore.HistoryCursor
	var next *orderstore.HistoryCursor
	checkedVisible := 0
	for rows.Next() {
		if selected == nil && len(items) == limit {
			next = &last
			break
		}
		var o usdcstore.Invoice
		var chain, firstHeight sql.NullInt64
		var payableUSDT, deliveryState string
		var tonRaw, tonAddress, tonAmount, memo sql.NullString
		var rate, base, adjustment, amount, profile sql.NullString
		if err := rows.Scan(&o.TradeID, &o.ProjectID, &o.ExternalID, &o.Method, &chain, &o.Contract,
			&o.Recipient, &o.PriceUSD, &payableUSDT, &o.PaymentURL, &o.Status, &o.CreatedAt, &o.ExpiresAt, &o.RawAmount,
			&tonRaw, &tonAddress, &tonAmount, &memo, &rate, &base, &adjustment, &amount,
			&o.AmountPolicy, &profile, &o.QuoteSourceVersion, &o.QuoteObservedAt,
			&firstHeight, &o.CallbackVersion, &deliveryState); err != nil {
			return nil, nil, orderstore.ErrUnavailable
		}
		if selected != nil {
			if checkedVisible >= len(selected) || o.ProjectID != project || o.TradeID != selected[checkedVisible] {
				return nil, nil, orderstore.ErrUnavailable
			}
			checkedVisible++
			if len(items) == limit {
				if next != nil {
					return nil, nil, orderstore.ErrUnavailable
				}
				// The extra selected row is the ordinary lookahead, not
				// part of this page. Validate identity but don't map its wire.
				next = &last
				continue
			}
		}
		o.CreatedAt, o.ExpiresAt, o.QuoteObservedAt = o.CreatedAt.UTC(), o.ExpiresAt.UTC(), o.QuoteObservedAt.UTC()
		if o.Method == usdcstore.Method {
			if !chain.Valid || !firstHeight.Valid || !rate.Valid || !base.Valid || !adjustment.Valid || !amount.Valid || !profile.Valid {
				return nil, nil, orderstore.ErrUnavailable
			}
			o.ChainID, o.StartHeight, o.Decimals = chain.Int64, firstHeight.Int64, usdcstore.Decimals
			o.RateUSDPerUSDC, o.BaseAmount, o.Adjustment, o.Amount, o.CallbackProfile =
				rate.String, base.String, adjustment.String, amount.String, profile.String
			item, ok := h.usdcOwnerHistory(project, o.TradeID, deliveryState, o)
			if !ok {
				return nil, nil, orderstore.ErrUnavailable
			}
			items = append(items, item)
		} else {
			order := orderstore.HistoryOrder{
				ProjectID: o.ProjectID, ExternalOrderID: o.ExternalID, TradeID: o.TradeID,
				Recipient: o.Recipient, PriceUSD: o.PriceUSD, PayableUSDT: payableUSDT,
				Status: o.Status, DeliveryState: deliveryState, PaymentURL: o.PaymentURL,
				CreatedAt: o.CreatedAt, ExpiresAt: o.ExpiresAt,
			}
			if o.Method == orderstore.TONNativeMethod || o.Method == orderstore.TONUSDTMethod {
				if !tonRaw.Valid || !tonAddress.Valid || !tonAmount.Valid || !memo.Valid {
					return nil, nil, orderstore.ErrUnavailable
				}
				order.TON = &orderstore.TONHistory{Method: o.Method, AddressRaw: tonRaw.String,
					Address: tonAddress.String, Amount: tonAmount.String, AmountRaw: o.RawAmount, Memo: memo.String}
			}
			item, ok := h.historyOrder(project, order)
			if !ok {
				return nil, nil, orderstore.ErrUnavailable
			}
			items = append(items, item)
		}
		last = orderstore.HistoryCursor{CreatedAt: o.CreatedAt, TradeID: o.TradeID}
	}
	if rows.Err() != nil || (selected != nil && checkedVisible != len(selected)) {
		return nil, nil, orderstore.ErrUnavailable
	}
	return items, next, nil
}
