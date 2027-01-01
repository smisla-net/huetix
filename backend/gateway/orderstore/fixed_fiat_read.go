package orderstore

import (
	"context"
	"database/sql"
	"errors"
	"regexp"

	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
	"github.com/shopspring/decimal"
)

const (
	FixedFiatCallbackProfileV2 = "huetix-paid-v2"
	FixedFiatCallbackProfileV3 = "huetix-paid-v3"
)

var (
	fixedFiatReadTradeID   = regexp.MustCompile("^[A-Za-z0-9]{18}$")
	fixedFiatReadProjectID = regexp.MustCompile("^prj_[a-f0-9]{32}$")
)

// FixedFiatSavedRead contains only an authenticated order identity and the
// approved checkout projection. Neither the pinned callback key/destination
// nor the quote's actor or other private evidence is returned.
type FixedFiatSavedRead struct {
	ProjectID       string `json:"-"` // internal scope proof, not part of the merchant/buyer wire
	Checkout        fiatorder.CheckoutV2
	ExternalOrderID string
	PaymentURL      string
	CallbackProfile string `json:"-"` // immutable wire label, never a private callback field
}

// Only these two static scopes are appended to this statement. The typed
// marker is deliberately broad enough to hold a partial/corrupt typed row;
// filtering on its complete validity would let it fall through as legacy.
// The binding is to the saved order's pinned callback version, never the
// project's current v1 pointer. No callback secret or destination is read.
const fixedFiatSavedReadSQL = `SELECT o.trade_id, o.project_id, o.external_order_id, o.method, o.recipient,
  CASE WHEN o.payable_raw=pg_catalog.trunc(o.payable_raw) AND o.payable_raw BETWEEN 1 AND
   115792089237316195423570985008687907853269984665640564039457584007913129639935
   THEN pg_catalog.trunc(o.payable_raw)::text END,
  CASE WHEN pg_catalog.octet_length(o.payment_url)<=512 THEN o.payment_url END,
  o.created_at, o.expires_at,
  CASE WHEN o.status='waiting' AND o.expires_at<=pg_catalog.clock_timestamp() THEN 'expired' ELSE o.status END,
  (o.method='usdt.bep20' AND o.chain_id=56 AND o.token_contract='` + TokenContract + `'
   AND o.price_usd IS NULL AND o.rate_usd_per_usdt IS NULL
   AND o.amount_policy IN ('` + fixedFiatBSCOrderPolicy + `','` + fiatorder.ManualAmountAlgorithmV2 + `')
   AND o.payable_usdt*1000000000000000000=o.payable_raw
   AND o.fixed_fiat_callback_version=o.callback_version
   AND o.fixed_fiat_callback_version>0 AND v.version=o.fixed_fiat_callback_version) IS TRUE,
  v.profile, CASE WHEN pg_catalog.octet_length(o.amount_policy)<=96 THEN o.amount_policy END,
  CASE WHEN pg_catalog.octet_length(o.fixed_fiat_terms_v1::text)<=8192 THEN o.fixed_fiat_terms_v1::text END,
  CASE WHEN pg_catalog.octet_length(o.base_usdt::text)<=80 THEN o.base_usdt::text END,
  CASE WHEN pg_catalog.octet_length(o.adjustment_usdt::text)<=80 THEN o.adjustment_usdt::text END,
  CASE WHEN pg_catalog.octet_length(o.quote_source_version)<=96 THEN o.quote_source_version END,
  o.quote_observed_at
FROM huetix_m0.orders o
LEFT JOIN huetix_m0.fixed_fiat_callback_versions v
  ON v.project_id=o.project_id AND v.version=o.fixed_fiat_callback_version
WHERE (o.fixed_fiat_terms_v1 IS NOT NULL OR o.fixed_fiat_callback_version IS NOT NULL
       OR o.amount_policy IN ('` + fixedFiatBSCOrderPolicy + `','` + fiatorder.ManualAmountAlgorithmV2 + `'))`

// ReadFixedFiatByTrade is for the existing public checkout capability (exact
// unguessable trade URL). It performs no quote, reservation, or state write.
func (s *Store) ReadFixedFiatByTrade(ctx context.Context, trade string) (FixedFiatSavedRead, error) {
	if !fixedFiatReadTradeID.MatchString(trade) {
		return FixedFiatSavedRead{}, ErrMissing
	}
	return s.readFixedFiatSaved(ctx, trade, "", true)
}

// ReadFixedFiatByReference requires the already authorized project chosen by
// the server. It does not turn a caller-supplied foreign reference into scope.
func (s *Store) ReadFixedFiatByReference(ctx context.Context, project, external string) (FixedFiatSavedRead, error) {
	if !fixedFiatReadProjectID.MatchString(project) || !validExternalID(external) {
		return FixedFiatSavedRead{}, ErrMissing
	}
	return s.readFixedFiatSaved(ctx, project, external, false)
}

func (s *Store) readFixedFiatSaved(ctx context.Context, first, external string, byTrade bool) (FixedFiatSavedRead, error) {
	var zero FixedFiatSavedRead
	if s == nil || s.DB == nil {
		return zero, ErrUnavailable
	}
	origin, err := checkoutOrigin(s.CheckoutOrigin)
	if err != nil {
		return zero, ErrUnavailable
	}
	return readFixedFiatSavedFrom(ctx, s.DB, origin, first, external, byTrade)
}

// The selected issuer also calls this under its ordinary locked and already
// authorized project transaction. Reader and replay use the identical decoder.
func readFixedFiatSavedFrom(ctx context.Context, q queryer, origin, first, external string, byTrade bool) (FixedFiatSavedRead, error) {
	var zero FixedFiatSavedRead
	query, args := fixedFiatSavedReadSQL+` AND o.project_id=$1 AND o.external_order_id=$2`, []any{first, external}
	if byTrade {
		query, args = fixedFiatSavedReadSQL+` AND o.trade_id=$1`, []any{first}
	}
	var row fiatorder.CheckoutRowV2
	var project, ref string
	var shaped bool
	var raw, link, profile, policy, saved, base, adjustment, source sql.NullString
	var observed sql.NullTime
	err := q.QueryRowContext(ctx, query, args...).Scan(
		&row.TradeID, &project, &ref, &row.Method, &row.Recipient, &raw, &link, &row.CreatedAt, &row.ExpiresAt,
		&row.Status, &shaped, &profile, &policy, &saved, &base, &adjustment, &source, &observed)
	if errors.Is(err, sql.ErrNoRows) {
		return zero, ErrMissing
	}
	if err != nil || !shaped || !raw.Valid || !link.Valid || !profile.Valid || !policy.Valid ||
		!saved.Valid || !source.Valid || !observed.Valid || !fixedFiatReadProjectID.MatchString(project) ||
		!validExternalID(ref) || (byTrade && row.TradeID != first) || (!byTrade && (project != first || ref != external)) ||
		link.String != origin+"/pay/checkout/"+row.TradeID {
		return zero, ErrUnavailable
	}
	row.PayableRaw = raw.String
	if policy.String == fiatorder.ManualAmountAlgorithmV2 && profile.String == FixedFiatCallbackProfileV3 {
		buyer, err := projectSavedCommonManualFiat(row, project, saved.String, source.String, observed.Time, base, adjustment)
		if err != nil {
			return zero, ErrUnavailable
		}
		return FixedFiatSavedRead{
			ProjectID: project, Checkout: buyer, ExternalOrderID: ref, PaymentURL: link.String, CallbackProfile: FixedFiatCallbackProfileV3,
		}, nil
	}
	if policy.String != fixedFiatBSCOrderPolicy || profile.String != FixedFiatCallbackProfileV2 {
		return zero, ErrUnavailable
	}
	terms, err := fiatorder.ReadSavedJSONV1(saved.String)
	if err != nil {
		return zero, ErrUnavailable
	}
	d := terms.DTO()
	if d.Evidence.Mode != fiatorder.Manual || source.String != d.Evidence.SourceRevision ||
		!observed.Time.Equal(d.Evidence.EffectiveAt) || !equalFixedFiatSavedDecimal(base, d.Allocation.BaseAsset) ||
		!equalFixedFiatSavedDecimal(adjustment, d.Allocation.Adjustment) {
		return zero, ErrUnavailable
	}
	buyer, err := fiatorder.ProjectCheckoutV2(row, terms)
	if err != nil {
		return zero, ErrUnavailable
	}
	return FixedFiatSavedRead{
		ProjectID: project, Checkout: buyer, ExternalOrderID: ref, PaymentURL: link.String, CallbackProfile: FixedFiatCallbackProfileV2,
	}, nil
}

// Numeric column scale is not the display scale. Check the saved exact amount
// without using it to generate buyer text or imposing a float round trip.
func equalFixedFiatSavedDecimal(column sql.NullString, canonical string) bool {
	if !column.Valid {
		return false
	}
	a, err := decimal.NewFromString(column.String)
	if err != nil {
		return false
	}
	b, err := decimal.NewFromString(canonical)
	return err == nil && a.Equal(b)
}
