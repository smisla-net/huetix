package orderstore

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
)

// ManualFiatHistoryPaidProfile is distinct from the frozen legacy and RUB
// formats. A typed order is decoded only through its pinned profile.
const ManualFiatHistoryPaidProfile = "huetix-paid-v3"

// OriginalFiatHistoryMoney describes recognized saved terms only; it is not
// a quote or a statement that the buyer or a merchant received funds.
type OriginalFiatHistoryMoney struct {
	Currency fiatamount.Currency `json:"fiat"`
	Scale    uint8               `json:"fiat_scale"`
	Minor    string              `json:"fiat_minor"`
	Amount   string              `json:"money"`
	Asset    string              `json:"actual_amount"`
	Atomic   string              `json:"actual_amount_raw"`
}

// SavedOriginalFiatEvidence is the shared row qualification for owner
// history and original-currency reports. The SQL caller has to verify the
// method, chain, contract, start height, typed shape, and exact same-project
// callback version before supplying these already bounded columns.
type SavedOriginalFiatEvidence struct {
	ProjectID, CallbackProfile, Terms string
	SourceRevision, Base, Adjustment  string
	SourceObservedAt                  time.Time
	Order                             fiatorder.CheckoutRowV2
}

// ProjectSavedOriginalFiat has no order/rate/write/provider access. The old
// decoder is never tried on a new-order profile or used as a fallback.
func ProjectSavedOriginalFiat(e SavedOriginalFiatEvidence) (OriginalFiatHistoryMoney, error) {
	bad := OriginalFiatHistoryMoney{}
	if !fixedFiatReadProjectID.MatchString(e.ProjectID) || !fixedFiatReadTradeID.MatchString(e.Order.TradeID) ||
		!manualRUBRecipient.MatchString(e.Order.Recipient) || e.Order.Method != fiatamount.BSCUSDTMethod ||
		e.Order.Recipient == "0x0000000000000000000000000000000000000000" || e.Order.Recipient == TokenContract ||
		e.Order.CreatedAt.IsZero() || e.Order.CreatedAt.Nanosecond() != 0 ||
		!e.Order.ExpiresAt.Equal(e.Order.CreatedAt.Add(20*time.Minute)) || e.SourceObservedAt.IsZero() {
		return bad, ErrUnavailable
	}
	switch e.Order.Status {
	case "waiting", "paid", "expired", "cancelled":
	default:
		return bad, ErrUnavailable
	}
	switch e.CallbackProfile {
	case FixedFiatCallbackProfileV2:
		terms, err := fiatorder.ReadSavedJSONV1(e.Terms)
		if err != nil {
			return bad, ErrUnavailable
		}
		v := terms.DTO()
		if v.Original.Currency != fiatamount.RUB || v.Allocation.Step > 4 ||
			v.Evidence.Mode != fiatorder.Manual || v.Evidence.SourceRevision != e.SourceRevision ||
			!v.Evidence.EffectiveAt.Equal(e.SourceObservedAt) ||
			!equalFixedFiatSavedDecimal(sql.NullString{String: e.Base, Valid: true}, v.Allocation.BaseAsset) ||
			!equalFixedFiatSavedDecimal(sql.NullString{String: e.Adjustment, Valid: true}, v.Allocation.Adjustment) {
			return bad, ErrUnavailable
		}
		view, err := fiatorder.ProjectCheckoutV2(e.Order, terms)
		if err != nil {
			return bad, ErrUnavailable
		}
		return OriginalFiatHistoryMoney{view.Fiat, view.Scale, view.Minor, view.Money, view.ActualAmount, view.PayableRaw}, nil
	case ManualFiatHistoryPaidProfile:
		v, err := fiatorder.DecodeManualTermsV2(e.Terms)
		if err != nil || v.Rule.ProjectID != e.ProjectID || v.Rule.ProjectRevision != e.SourceRevision ||
			!v.Rule.StartsAt.Equal(e.SourceObservedAt) || !v.IssuedAt.Truncate(time.Second).Equal(e.Order.CreatedAt) ||
			v.Allocation.Step > fiatamount.ManualMaxAdjustmentV2 || v.Allocation.PayableRaw != e.Order.PayableRaw ||
			!equalFixedFiatSavedDecimal(sql.NullString{String: e.Base, Valid: true}, v.Allocation.BaseAsset) ||
			!equalFixedFiatSavedDecimal(sql.NullString{String: e.Adjustment, Valid: true}, v.Allocation.Adjustment) {
			return bad, ErrUnavailable
		}
		return OriginalFiatHistoryMoney{v.Original.Currency, v.Original.Scale, v.Original.Minor, v.Original.Decimal,
			v.Allocation.PayableAsset, v.Allocation.PayableRaw}, nil
	default:
		return bad, ErrUnavailable
	}
}

// ManualFiatOwnerHistoryItem is a new read model. The existing owner list
// DTO and legacy USD payment/checkout projections are unchanged.
type ManualFiatOwnerHistoryItem struct {
	OriginalFiatHistoryMoney
	TradeID         string    `json:"trade_id"`
	ExternalOrderID string    `json:"external_order_id"`
	Method          string    `json:"trade_type"`
	Status          string    `json:"status"`
	DeliveryState   string    `json:"delivery_state"`
	CreatedAt       time.Time `json:"created_at"`
	ExpiresAt       time.Time `json:"expires_at"`
}

const manualFiatOwnerHistorySQL = `
WITH page AS MATERIALIZED (
 SELECT o.project_id,o.trade_id,o.external_order_id,o.method,o.recipient,o.created_at,o.expires_at,
  CASE WHEN o.status='waiting' AND o.expires_at<=pg_catalog.transaction_timestamp() THEN 'expired' ELSE o.status END AS state,
  (o.method='usdt.bep20' AND o.chain_id=56 AND o.token_contract=$6 AND o.start_height>0
    AND o.price_usd IS NULL AND o.rate_usd_per_usdt IS NULL
    AND o.fixed_fiat_callback_version=o.callback_version AND o.fixed_fiat_callback_version>0
    AND o.payable_raw=pg_catalog.trunc(o.payable_raw)
    AND o.payable_raw BETWEEN 1 AND 115792089237316195423570985008687907853269984665640564039457584007913129639935
    AND o.payable_usdt*1000000000000000000=o.payable_raw) IS TRUE AS shaped,
  o.amount_policy,
  CASE WHEN pg_catalog.octet_length(o.fixed_fiat_terms_v1::text)<=8192 THEN o.fixed_fiat_terms_v1::text END AS terms,
  CASE WHEN o.payable_raw BETWEEN 1 AND 115792089237316195423570985008687907853269984665640564039457584007913129639935
    AND o.payable_raw=pg_catalog.trunc(o.payable_raw) THEN pg_catalog.trunc(o.payable_raw)::text END AS raw,
  CASE WHEN pg_catalog.octet_length(o.base_usdt::text)<=80 THEN o.base_usdt::text END AS base,
  CASE WHEN pg_catalog.octet_length(o.adjustment_usdt::text)<=80 THEN o.adjustment_usdt::text END AS adjustment,
  CASE WHEN pg_catalog.octet_length(o.quote_source_version)<=96 THEN o.quote_source_version END AS revision,
  o.quote_observed_at AS observed,o.fixed_fiat_callback_version
 FROM huetix_m0.orders o
 WHERE o.project_id=$1 AND ($2::text IS NULL OR o.trade_id=$2)
   AND ($3::timestamptz IS NULL OR (o.created_at,o.trade_id COLLATE pg_catalog."C")<($3,$4::text))
   AND (o.fixed_fiat_terms_v1 IS NOT NULL OR o.fixed_fiat_callback_version IS NOT NULL OR o.amount_policy IN ($7,$8))
 ORDER BY o.created_at DESC,o.trade_id COLLATE pg_catalog."C" DESC LIMIT $5
)
SELECT p.project_id,p.trade_id,p.external_order_id,p.method,p.recipient,p.created_at,p.expires_at,p.state,
 p.shaped,p.amount_policy,p.terms,p.raw,p.base,p.adjustment,p.revision,p.observed,v.profile,
 CASE WHEN p.state<>'paid' THEN 'not_started'
   WHEN b.event_id IS NULL THEN 'unavailable'
   WHEN d.state IS NULL OR d.state IN ('pending','sending') THEN 'pending'
   WHEN d.state='retry' THEN 'retry'
   WHEN d.state='delivered' THEN 'acknowledged'
   ELSE 'unavailable' END
FROM page p
LEFT JOIN huetix_m0.fixed_fiat_callback_versions v ON (v.project_id,v.version)=(p.project_id,p.fixed_fiat_callback_version)
LEFT JOIN huetix_m0.callback_outbox b ON (b.project_id,b.trade_id)=(p.project_id,p.trade_id) AND p.state='paid'
LEFT JOIN huetix_m0.callback_delivery d ON d.event_id=b.event_id
ORDER BY p.created_at DESC,p.trade_id COLLATE pg_catalog."C" DESC
`

// ReadManualFiatOwnerHistory is a scoped read leaf, not an authorization
// or a mount. Only the already authorized common-runtime owner surface may
// invoke it. The caller supplies its exact V3-profile admission for the
// same read-only transaction; a missing or stale admission is not a fallback.
// Legacy USD remains on the existing route; historical typed RUB is also
// returned here without changing its quote, policy or callback status.
func (s *Store) ReadManualFiatOwnerHistory(ctx context.Context, project string, limit int, before *HistoryCursor,
	trade *string, admit func(context.Context, *sql.Tx) error) ([]ManualFiatOwnerHistoryItem, bool, error) {
	if s == nil || s.DB == nil || admit == nil {
		return nil, false, ErrUnavailable
	}
	if !fixedFiatReadProjectID.MatchString(project) || limit < 1 || limit > MaxHistoryPage ||
		(before != nil && (before.CreatedAt.IsZero() || !fixedFiatReadTradeID.MatchString(before.TradeID))) ||
		(trade != nil && (limit != 1 || before != nil || !fixedFiatReadTradeID.MatchString(*trade))) {
		return nil, false, ErrInvalid
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, false, ErrUnavailable
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO pg_catalog, pg_temp"); err != nil || admit(ctx, tx) != nil {
		return nil, false, ErrUnavailable
	}
	var keyTime *time.Time
	var keyTrade string
	if before != nil {
		keyTime, keyTrade = &before.CreatedAt, before.TradeID
	}
	take := limit + 1
	if trade != nil {
		take = 1
	}
	rows, err := tx.QueryContext(ctx, manualFiatOwnerHistorySQL, project, trade, keyTime, keyTrade, take,
		TokenContract, fixedFiatBSCOrderPolicy, fiatorder.ManualAmountAlgorithmV2)
	if err != nil {
		return nil, false, ErrUnavailable
	}
	defer rows.Close()
	out := make([]ManualFiatOwnerHistoryItem, 0, take)
	seen := make(map[string]struct{}, take)
	prior := before
	for rows.Next() {
		var item ManualFiatOwnerHistoryItem
		var p, policy string
		var recipient, terms, raw, base, adjustment, revision, profile sql.NullString
		var observed sql.NullTime
		var shaped bool
		if err := rows.Scan(&p, &item.TradeID, &item.ExternalOrderID, &item.Method, &recipient, &item.CreatedAt,
			&item.ExpiresAt, &item.Status, &shaped, &policy, &terms, &raw, &base, &adjustment, &revision, &observed,
			&profile, &item.DeliveryState); err != nil {
			return nil, false, ErrUnavailable
		}
		_, duplicate := seen[item.TradeID]
		if p != project || duplicate || len(out) == take || (trade != nil && *trade != item.TradeID) ||
			(prior != nil && (!item.CreatedAt.Before(prior.CreatedAt) &&
				(!item.CreatedAt.Equal(prior.CreatedAt) || item.TradeID >= prior.TradeID))) ||
			!validExternalID(item.ExternalOrderID) || !shaped || !recipient.Valid || !terms.Valid || !raw.Valid ||
			!base.Valid || !adjustment.Valid || !revision.Valid || !observed.Valid || !profile.Valid ||
			!((policy == fixedFiatBSCOrderPolicy && profile.String == FixedFiatCallbackProfileV2) ||
				(policy == fiatorder.ManualAmountAlgorithmV2 && profile.String == ManualFiatHistoryPaidProfile)) {
			return nil, false, ErrUnavailable
		}
		m, err := ProjectSavedOriginalFiat(SavedOriginalFiatEvidence{
			ProjectID: p, CallbackProfile: profile.String, Terms: terms.String,
			SourceRevision: revision.String, Base: base.String, Adjustment: adjustment.String, SourceObservedAt: observed.Time,
			Order: fiatorder.CheckoutRowV2{TradeID: item.TradeID, Method: item.Method, Recipient: recipient.String,
				PayableRaw: raw.String, Status: item.Status, CreatedAt: item.CreatedAt, ExpiresAt: item.ExpiresAt},
		})
		if err != nil {
			return nil, false, ErrUnavailable
		}
		item.OriginalFiatHistoryMoney = m
		item.CreatedAt, item.ExpiresAt = item.CreatedAt.UTC(), item.ExpiresAt.UTC()
		out = append(out, item)
		seen[item.TradeID] = struct{}{}
		prior = &HistoryCursor{CreatedAt: item.CreatedAt, TradeID: item.TradeID}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || tx.Commit() != nil {
		return nil, false, ErrUnavailable
	}
	if trade != nil && len(out) == 0 {
		return nil, false, ErrMissing
	}
	if len(out) > limit {
		return out[:limit], true, nil
	}
	return out, false, nil
}
