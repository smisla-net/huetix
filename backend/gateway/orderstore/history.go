package orderstore

import (
	"context"
	"database/sql"
	"time"
)

const MaxHistoryPage = 100

type HistoryCursor struct {
	CreatedAt time.Time
	TradeID   string
}

type HistoryOrder struct {
	ProjectID, ExternalOrderID, TradeID, Recipient string
	PriceUSD, PayableUSDT, Status, DeliveryState   string
	PaymentURL                                     string
	CreatedAt, ExpiresAt                           time.Time
	TxHash                                         *string
	TON                                            *TONHistory
}

type TONHistory struct{ Method, AddressRaw, Address, AmountRaw, Amount, Memo string }

// ListProjectOrders reads an authorized project's saved invoices and delivery
// state in one snapshot, without consulting the quote or BSC source.
func (s *Store) ListProjectOrders(ctx context.Context, projectID string, limit int, before *HistoryCursor) ([]HistoryOrder, bool, error) {
	if projectID == "" || limit < 1 || limit > MaxHistoryPage || (before != nil && (before.CreatedAt.IsZero() || before.TradeID == "")) {
		return nil, false, ErrInvalid
	}
	orders, err := s.readHistory(ctx, projectID, nil, limit+1, before)
	if err != nil {
		return nil, false, err
	}
	if len(orders) > limit {
		return orders[:limit], true, nil
	}
	return orders, false, nil
}

// ReadProjectOrder includes the exact order's settled transaction evidence.
// The caller must authorize the same project passed to this query.
func (s *Store) ReadProjectOrder(ctx context.Context, projectID, tradeID string) (HistoryOrder, error) {
	if projectID == "" || tradeID == "" {
		return HistoryOrder{}, ErrMissing
	}
	orders, err := s.readHistory(ctx, projectID, &tradeID, 1, nil)
	if err != nil {
		return HistoryOrder{}, err
	}
	if len(orders) == 0 {
		return HistoryOrder{}, ErrMissing
	}
	return orders[0], nil
}

func (s *Store) readHistory(ctx context.Context, projectID string, exactTradeID *string, limit int, before *HistoryCursor) ([]HistoryOrder, error) {
	if s == nil || s.DB == nil {
		return nil, ErrUnavailable
	}
	return s.readHistoryRows(ctx, s.DB, projectID, exactTradeID, limit, before, nil)
}

type historyRowsQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// selected is nil for the ordinary catalog. The tagged typed-catalog
// caller can pass only already validated IDs in the same read snapshot.
func (s *Store) readHistoryRows(ctx context.Context, q historyRowsQuery, projectID string, exactTradeID *string,
	limit int, before *HistoryCursor, selected []string) ([]HistoryOrder, error) {
	var createdAt *time.Time
	var cursorTradeID string
	if before != nil {
		createdAt, cursorTradeID = &before.CreatedAt, before.TradeID
	}
	// Both the old RUB pilot and the common terms save no USD price.
	// Exclude typed BSC rows before keyset paging and exact detail lookup.
	// price_usd already exists on legacy schemas; no typed column is needed.
	const pricedLegacyBSC = "(" + legacyBSCOrderPredicate + " AND price_usd IS NOT NULL)"
	admitted, extras, native, hash := " AND "+pricedLegacyBSC, "", "", "effect.tx_hash"
	if s.TONCatalog {
		// This projection understands only the already implemented legacy rails.
		// Exclude every other row before keyset comparison and lookahead.
		admitted = " AND ((method = 'usdt.bep20' AND " + pricedLegacyBSC + ") OR " +
			"(method IN ('" + TONNativeMethod + "','" + TONUSDTMethod + "') AND chain_id IS NULL AND token_contract IS NULL))"
		extras = ",method,ton_owner_raw,ton_friendly,trunc(payable_raw)::text AS payable_raw,ton_payable_amount,ton_memo"
		native = ",page.method,page.ton_owner_raw,page.ton_friendly,page.payable_raw,page.ton_payable_amount::text,page.ton_memo"
		hash = "coalesce(effect.tx_hash,encode(effect.ton_tx_hash,'hex'))"
	}
	args := []any{projectID, createdAt, cursorTradeID, limit, exactTradeID}
	selection := ""
	if selected != nil {
		selection = " AND trade_id = ANY($6::text[])"
		args = append(args, selected)
	}
	rows, err := q.QueryContext(ctx, `
SELECT page.project_id, page.external_order_id, page.trade_id, coalesce(page.recipient,''),
       page.price_usd::text, coalesce(page.payable_usdt::text,''), page.payment_state, page.created_at, page.expires_at,
       page.payment_url, `+hash+`,
       CASE
         WHEN page.payment_state <> 'paid' THEN 'not_started'
         WHEN o.event_id IS NULL THEN 'unavailable'
         WHEN d.state IS NULL OR d.state IN ('pending','sending') THEN 'pending'
         WHEN d.state = 'retry' THEN 'retry'
         WHEN d.state = 'delivered' THEN 'acknowledged'
         ELSE 'unavailable'
       END`+native+`
FROM (
    SELECT project_id, external_order_id, trade_id, recipient, price_usd, payable_usdt,
           `+effectiveOrderStatus+` AS payment_state, created_at, expires_at, payment_url`+extras+`
    FROM huetix_m0.orders
    WHERE project_id = $1`+admitted+` AND ($2::timestamptz IS NULL OR (created_at, trade_id) < ($2, $3::text))
        AND ($5::text IS NULL OR trade_id = $5)`+selection+`
    ORDER BY created_at DESC, trade_id DESC LIMIT $4
) page
LEFT JOIN huetix_m0.callback_outbox o
    ON page.payment_state = 'paid' AND o.project_id = page.project_id AND o.trade_id = page.trade_id
LEFT JOIN huetix_m0.callback_delivery d ON d.event_id = o.event_id
LEFT JOIN huetix_m0.payment_effects effect
    ON $5::text IS NOT NULL AND page.payment_state = 'paid' AND effect.project_id = page.project_id AND effect.trade_id = page.trade_id
ORDER BY page.created_at DESC, page.trade_id DESC`, args...)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rows.Close()
	orders := make([]HistoryOrder, 0, limit)
	for rows.Next() {
		var order HistoryOrder
		var txHash sql.NullString
		var method string
		var rawAddress, address, rawAmount, amount, memo sql.NullString
		columns := []any{&order.ProjectID, &order.ExternalOrderID, &order.TradeID, &order.Recipient,
			&order.PriceUSD, &order.PayableUSDT, &order.Status, &order.CreatedAt, &order.ExpiresAt,
			&order.PaymentURL, &txHash, &order.DeliveryState}
		if s.TONCatalog {
			columns = append(columns, &method, &rawAddress, &address, &rawAmount, &amount, &memo)
		}
		if err := rows.Scan(columns...); err != nil {
			return nil, ErrUnavailable
		}
		if method == TONNativeMethod || method == TONUSDTMethod {
			if !rawAddress.Valid || !address.Valid || !rawAmount.Valid || !amount.Valid || !memo.Valid {
				return nil, ErrUnavailable
			}
			order.TON = &TONHistory{Method: method, AddressRaw: rawAddress.String, Address: address.String, AmountRaw: rawAmount.String, Amount: amount.String, Memo: memo.String}
		}
		order.CreatedAt, order.ExpiresAt = order.CreatedAt.UTC(), order.ExpiresAt.UTC()
		if txHash.Valid && txHash.String != "" {
			order.TxHash = &txHash.String
		}
		orders = append(orders, order)
	}
	if rows.Err() != nil {
		return nil, ErrUnavailable
	}
	return orders, nil
}
