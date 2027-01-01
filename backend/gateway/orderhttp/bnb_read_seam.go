package orderhttp

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

// BNBSQLReader reads native BNB invoices. The HTTP dispatch resolves
// owner project scope before querying.
type BNBSQLReader struct{ DB *sql.DB }

func (r BNBSQLReader) Lookup(ctx context.Context, project, value string, byTrade bool) (string, bnbstore.Invoice, error) {
	if r.DB == nil || (project != "" && !projectPattern.MatchString(project)) ||
		(byTrade && !validTradeID(value)) || (!byTrade && (project == "" || !validReference(value))) {
		return "", bnbstore.Invoice{}, orderstore.ErrInvalid
	}
	predicate := "project_id=$1 AND external_order_id=$2"
	if byTrade {
		predicate = "($1='' OR project_id=$1) AND trade_id=$2"
	}
	var method string
	if err := r.DB.QueryRowContext(ctx, `SELECT method FROM huetix_m0.orders WHERE `+predicate, project, value).Scan(&method); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", bnbstore.Invoice{}, orderstore.ErrMissing
		}
		return "", bnbstore.Invoice{}, orderstore.ErrUnavailable
	}
	if method != bnbsource.Method {
		return method, bnbstore.Invoice{}, nil
	}
	o, err := r.native(ctx, predicate, project, value)
	return method, o, err
}

const bnbColumns = `trade_id,project_id,external_order_id,method,recipient,chain_id,start_height,
	  callback_version,payment_url,created_at,expires_at,CASE WHEN status='waiting' AND expires_at<=clock_timestamp() THEN 'expired' ELSE status END,
	  price_usd::text,bnb_rate_usd_per_asset::text,quote_source_version,amount_policy,quote_observed_at,
	  trim_scale(bnb_base_amount)::text,trim_scale(bnb_adjustment_amount)::text,trim_scale(bnb_payable_amount)::text,
	  trunc(bnb_base_amount*1000000000000000000)::text,trunc(bnb_adjustment_amount*1000000000000000000)::text,
	  trunc(payable_raw)::text,bnb_callback_profile`

type nativeBNBScanner interface{ Scan(...any) error }

func (r BNBSQLReader) native(ctx context.Context, predicate, project, value string) (bnbstore.Invoice, error) {
	o, err := scanNativeBNB(r.DB.QueryRowContext(ctx, `SELECT `+bnbColumns+` FROM huetix_m0.orders
	  WHERE (`+predicate+`) AND method='bsc.bnb' AND chain_id=56 AND token_contract IS NULL`, project, value))
	if err != nil {
		return bnbstore.Invoice{}, orderstore.ErrUnavailable
	} // classified native never falls back
	return o, nil
}

func scanNativeBNB(row nativeBNBScanner) (bnbstore.Invoice, error) {
	var o bnbstore.Invoice
	err := row.Scan(
		&o.TradeID, &o.ProjectID, &o.ExternalOrderID, &o.Method, &o.Recipient, &o.ChainID, &o.StartHeight, &o.CallbackVersion,
		&o.PaymentURL, &o.CreatedAt, &o.ExpiresAt, &o.Status,
		&o.Terms.PriceUSD, &o.Terms.RateUSDPerBNB, &o.Terms.QuoteSourceVersion, &o.Terms.AmountPolicy, &o.Terms.QuoteObservedAt,
		&o.Amount.BaseBNB, &o.Amount.AdjustmentBNB, &o.Amount.PayableBNB,
		&o.Amount.BaseWei, &o.Amount.AdjustmentWei, &o.Amount.PayableWei, &o.CallbackProfile)
	if err != nil {
		return bnbstore.Invoice{}, err
	}
	o.CreatedAt, o.ExpiresAt, o.Terms.QuoteObservedAt = o.CreatedAt.UTC(), o.ExpiresAt.UTC(), o.Terms.QuoteObservedAt.UTC()
	return o, nil
}

// ListProjectNative returns native BNB orders for the project's history.
// The history handler queries all allowed methods with the same cursor and
// merges their results before returning a page.
func (r BNBSQLReader) ListProjectNative(ctx context.Context, project string, limit int, cursor *orderstore.HistoryCursor) ([]bnbstore.Invoice, *orderstore.HistoryCursor, error) {
	if r.DB == nil || !projectPattern.MatchString(project) || limit < 1 || limit > orderstore.MaxHistoryPage ||
		(cursor != nil && (cursor.CreatedAt.IsZero() || !validTradeID(cursor.TradeID))) {
		return nil, nil, orderstore.ErrInvalid
	}
	var after *time.Time
	var trade string
	if cursor != nil {
		after, trade = &cursor.CreatedAt, cursor.TradeID
	}
	rows, err := r.DB.QueryContext(ctx, `SELECT `+bnbColumns+` FROM huetix_m0.orders
	  WHERE project_id=$1 AND method='bsc.bnb' AND chain_id=56 AND token_contract IS NULL
	  AND ($2::timestamptz IS NULL OR (created_at,trade_id)<($2,$3::text))
	  ORDER BY created_at DESC,trade_id DESC LIMIT $4`, project, after, trade, limit+1)
	if err != nil {
		return nil, nil, orderstore.ErrUnavailable
	}
	defer rows.Close()
	result := make([]bnbstore.Invoice, 0, limit)
	var next *orderstore.HistoryCursor
	for rows.Next() {
		o, err := scanNativeBNB(rows)
		if err != nil || o.ProjectID != project || !validBNBInvoice(o) {
			return nil, nil, orderstore.ErrUnavailable
		}
		if len(result) == limit {
			last := result[len(result)-1]
			next = &orderstore.HistoryCursor{CreatedAt: last.CreatedAt, TradeID: last.TradeID}
			break
		}
		result = append(result, o)
	}
	if rows.Err() != nil {
		return nil, nil, orderstore.ErrUnavailable
	}
	return result, next, nil
}

// BNBOrderReader is a read-only boundary. Implementations must classify
// before scanning amount/contract fields. A known non-native rail returns
// its literal method without constructing a BNB row.
type BNBOrderReader interface {
	Lookup(context.Context, string, string, bool) (string, bnbstore.Invoice, error)
}

// resolveBNBOrder requires the authenticated project for owner reads and
// the exact HTTPS trade authority for public buyer reads. It uses the
// configured server-side reader. A selected native or invalid method never
// falls through to the legacy getter.
func resolveBNBOrder(ctx context.Context, reader BNBOrderReader, project, key string, byTrade bool) (bnbstore.Invoice, bool, int) {
	if reader == nil {
		return bnbstore.Invoice{}, false, 0
	}
	if (project != "" && !projectPattern.MatchString(project)) ||
		(byTrade && !validTradeID(key)) || (!byTrade && (project == "" || !validReference(key))) {
		return bnbstore.Invoice{}, true, http.StatusNotFound
	}
	method, o, err := reader.Lookup(ctx, project, key, byTrade)
	if errors.Is(err, orderstore.ErrMissing) {
		return bnbstore.Invoice{}, true, http.StatusNotFound
	}
	if err != nil {
		return bnbstore.Invoice{}, true, http.StatusServiceUnavailable
	}
	switch method {
	case "usdt.bep20", "usdc.bep20", orderstore.TONNativeMethod, orderstore.TONUSDTMethod, "usdt.trc20", "tron.trx":
		return bnbstore.Invoice{}, false, 0
	case "usdt.erc20", "usdc.erc20", "ethereum.eth":
		// Let the typed Ethereum reader validate known persisted methods.
		// The create-only ethereum.erc20 alias is not a stored method.
		return bnbstore.Invoice{}, false, 0
	case bnbsource.Method:
		if !validBNBInvoice(o) || (project != "" && o.ProjectID != project) ||
			(byTrade && o.TradeID != key) || (!byTrade && o.ExternalOrderID != key) {
			return bnbstore.Invoice{}, true, http.StatusServiceUnavailable
		}
		return o, true, http.StatusOK
	default:
		return bnbstore.Invoice{}, true, http.StatusServiceUnavailable
	}
}
