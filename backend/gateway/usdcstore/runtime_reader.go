package usdcstore

import (
	"context"
	"database/sql"
	"errors"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

// RuntimeReader reads immutable USDC invoices independently of issuance and RPC readiness.
// The caller must establish the appropriate project or public checkout authority.
type RuntimeReader struct{ DB *sql.DB }

func (r RuntimeReader) ByTrade(ctx context.Context, tradeID string) (Invoice, error) {
	return r.read(ctx, "trade_id=$4", tradeID)
}

func (r RuntimeReader) ByProjectTrade(ctx context.Context, project, tradeID string) (Invoice, error) {
	return r.read(ctx, "project_id=$4 AND trade_id=$5", project, tradeID)
}

func (r RuntimeReader) ByReference(ctx context.Context, project, external string) (Invoice, error) {
	return r.read(ctx, "project_id=$4 AND external_order_id=$5", project, external)
}

func (r RuntimeReader) read(ctx context.Context, predicate string, args ...any) (Invoice, error) {
	if r.DB == nil {
		return Invoice{}, orderstore.ErrUnavailable
	}
	var o Invoice
	err := r.DB.QueryRowContext(ctx, `SELECT trade_id,project_id,external_order_id,method,chain_id,token_contract,recipient,
	  price_usd::text,usdc_rate_usd_per_asset::text,usdc_base_amount::text,usdc_adjustment_amount::text,usdc_payable_amount::text,
	  trunc(payable_raw)::text,quote_source_version,amount_policy,usdc_callback_profile,payment_url,start_height,callback_version,
	  quote_observed_at,created_at,expires_at,CASE WHEN status='waiting' AND expires_at<=clock_timestamp() THEN 'expired' ELSE status END
	  FROM huetix_m0.orders WHERE method=$1 AND token_contract=$2 AND chain_id=$3 AND `+predicate,
		append([]any{Method, Contract, 56}, args...)...).Scan(
		&o.TradeID, &o.ProjectID, &o.ExternalID, &o.Method, &o.ChainID, &o.Contract, &o.Recipient, &o.PriceUSD, &o.RateUSDPerUSDC,
		&o.BaseAmount, &o.Adjustment, &o.Amount, &o.RawAmount, &o.QuoteSourceVersion, &o.AmountPolicy, &o.CallbackProfile,
		&o.PaymentURL, &o.StartHeight, &o.CallbackVersion, &o.QuoteObservedAt, &o.CreatedAt, &o.ExpiresAt, &o.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return Invoice{}, orderstore.ErrMissing
	}
	if err != nil {
		return Invoice{}, orderstore.ErrUnavailable
	}
	o.Decimals = Decimals
	o.QuoteObservedAt, o.CreatedAt, o.ExpiresAt = o.QuoteObservedAt.UTC(), o.CreatedAt.UTC(), o.ExpiresAt.UTC()
	return o, nil
}

// GuardRuntimeIntent checks the shared reference after authorization. Call it
// again under the existing project lock for the final issuance transaction.
func GuardRuntimeIntent(ctx context.Context, tx *sql.Tx, project, ref, requestedMethod string) error {
	if tx == nil || project == "" || ref == "" || requestedMethod == "" {
		return orderstore.ErrInvalid
	}
	var saved string
	err := tx.QueryRowContext(ctx, `SELECT method FROM huetix_m0.orders WHERE project_id=$1 AND external_order_id=$2`,
		project, ref).Scan(&saved)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return orderstore.ErrUnavailable
	}
	if saved != requestedMethod {
		return orderstore.ErrIntentConflict
	}
	return nil
}
