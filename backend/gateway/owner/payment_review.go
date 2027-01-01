package owner

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/tonsource"
)

const tonPaymentReviewLimit = 50

type tonPaymentReviewItem struct {
	TradeID       string    `json:"trade_id"`
	Method        string    `json:"method"`
	Disposition   string    `json:"disposition"`
	TxHash        string    `json:"tx_hash"`
	ReceivedAt    time.Time `json:"received_at"`
	ExpectedRaw   string    `json:"expected_raw"`
	ObservedRaw   string    `json:"observed_raw"`
	AssetDecimals int       `json:"asset_decimals"`
}

type tonPaymentReview struct {
	Coverage string                 `json:"coverage"`
	Limit    int                    `json:"limit"`
	HasMore  bool                   `json:"has_more"`
	Items    []tonPaymentReviewItem `json:"items"`
}

// Apply exact saved order attribution independently of the disposition's
// optional project/trade fields. It has no FK to orders for non-booked rows.
// The inbox primary key covers (network, account_raw, tx_hash). LIMIT 1
// preserves the unique receipt lookup and prevents flattening it into a broad
// same-account join before checking the memo and eligibility. The response
// limit and all proof checks still apply outside the exact lookup.
const tonPaymentReviewBaseSQL = `
SELECT o.trade_id, i.method, d.disposition, encode(i.tx_hash, 'hex'), i.tx_at,
       trunc(o.payable_raw)::text, trunc(i.raw_amount)::text
FROM huetix_m0.projects p
JOIN huetix_m0.ton_dispositions d ON d.project_id=p.id
JOIN huetix_m0.orders o ON (o.project_id,o.trade_id,o.ton_receiving_account)=(p.id,d.trade_id,d.account_raw)
JOIN huetix_m0.ton_owners own ON (own.project_id,own.owner_raw)=(p.id,o.ton_owner_raw)
JOIN LATERAL (
  SELECT hit.* FROM huetix_m0.ton_inbox hit
  WHERE (hit.network,hit.account_raw,hit.tx_hash)=(d.network,d.account_raw,d.tx_hash)
  LIMIT 1
) i ON (i.method,i.account_raw)=(o.method,o.ton_receiving_account)
  AND i.memo=convert_to(o.ton_memo,'UTF8')
JOIN huetix_m0.ton_watch w ON (w.network,w.account_raw,w.method)=(i.network,i.account_raw,i.method)
WHERE p.id=$1 AND p.owner_username=$2 AND d.network=$3 AND d.paid_event_id IS NULL
  AND NOT i.incident AND NOT w.incident AND i.lt<=w.last_lt AND i.raw_amount>0 AND i.review=''
  AND (
    (i.method=$4 AND i.mode IN ($5,$6)) OR
    (i.method=$7 AND i.mode='jetton_internal_transfer' AND
      (i.jetton_owner_raw,i.jetton_master_raw)=(o.ton_owner_raw,o.ton_jetton_master_raw) AND
      octet_length(i.jetton_code_hash)=32 AND i.jetton_verified_mc IS NOT NULL)
  )
  AND NOT EXISTS (
    SELECT 1 FROM huetix_m0.payment_effects e
    WHERE (e.ton_network,e.ton_account_raw,e.ton_tx_hash)=(i.network,i.account_raw,i.tx_hash)
  )
  AND CASE
    WHEN i.lt<=o.ton_start_lt OR i.tx_at<o.created_at THEN d.disposition='legacy_boundary'
    WHEN i.tx_at>=o.expires_at THEN d.disposition='late'
    WHEN i.raw_amount<o.payable_raw THEN d.disposition='underpayment'
    WHEN i.raw_amount>o.payable_raw THEN d.disposition='overpayment'
    WHEN o.status='cancelled' THEN d.disposition='cancelled'
    WHEN o.status='paid' THEN d.disposition='already_paid'
    ELSE false
  END
`

const tonPaymentReviewOrderSQL = "ORDER BY i.tx_at DESC,i.account_raw,i.lt,i.tx_hash LIMIT $8"
const tonPaymentReviewSQL = tonPaymentReviewBaseSQL + tonPaymentReviewOrderSQL
const tonPaymentReviewByTradeSQL = tonPaymentReviewBaseSQL + "  AND o.trade_id=$9\n" + tonPaymentReviewOrderSQL

func parseTONReviewTrade(raw string, forceQuery bool) (string, bool) {
	if raw == "" && !forceQuery {
		return "", true
	}
	trade, ok := strings.CutPrefix(raw, "trade_id=")
	return trade, ok && validTONPaymentReviewTradeID(trade)
}

func validTONPaymentReviewTradeID(trade string) bool {
	if len(trade) != 18 {
		return false
	}
	for i := 0; i < len(trade); i++ {
		b := trade[i]
		switch {
		case b >= '0' && b <= '9', b >= 'A' && b <= 'Z', b >= 'a' && b <= 'z':
		default:
			return false
		}
	}
	return true
}

func (s *Service) readTONPaymentReview(c *gin.Context) {
	ctx, stop := context.WithTimeout(c.Request.Context(), 1500*time.Millisecond)
	defer stop()
	project := c.Param("project_id")
	authorized := func() bool {
		switch err := s.authorizeProject(ctx, s.db, c.Request, project); {
		case err == nil:
			return true
		case errors.Is(err, ErrUnauthorized):
			failure(c, http.StatusForbidden, "auth.session_expired")
		case errors.Is(err, ErrNotFound):
			missing(c)
		default:
			unavailable(c)
		}
		return false
	}
	if !authorized() {
		return
	}
	session, ok := s.session(c.Request, true)
	if !ok {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	trade, ok := parseTONReviewTrade(c.Request.URL.RawQuery, c.Request.URL.ForceQuery)
	if !ok || (trade != "" && (c.Request.ContentLength != 0 || len(c.Request.TransferEncoding) != 0)) {
		invalid(c)
		return
	}
	result, err := s.loadTONPaymentReview(ctx, project, session.Admin, trade)
	if err != nil {
		unavailable(c)
		return
	}
	// Database waits can outlive a logout, expiry, or change of ownership.
	if !authorized() {
		return
	}
	if current, valid := s.session(c.Request, true); !valid || current != session {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	success(c, http.StatusOK, result)
}

func (s *Service) loadTONPaymentReview(ctx context.Context, project, admin, trade string) (tonPaymentReview, error) {
	result := tonPaymentReview{
		Coverage: "saved_order_linked_ton_review",
		Limit:    tonPaymentReviewLimit,
		Items:    make([]tonPaymentReviewItem, 0),
	}
	query := tonPaymentReviewSQL
	args := []any{project, admin, orderstore.TONNetwork,
		orderstore.TONNativeMethod, tonsource.NativeActive, tonsource.NativeUninit, orderstore.TONUSDTMethod, tonPaymentReviewLimit + 1}
	if trade != "" {
		query = tonPaymentReviewByTradeSQL
		args = append(args, trade)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var item tonPaymentReviewItem
		if err := rows.Scan(&item.TradeID, &item.Method, &item.Disposition, &item.TxHash, &item.ReceivedAt,
			&item.ExpectedRaw, &item.ObservedRaw); err != nil {
			return result, err
		}
		item.ReceivedAt = item.ReceivedAt.UTC()
		item.AssetDecimals = orderstore.TONNativeDecimals
		if item.Method == orderstore.TONUSDTMethod {
			item.AssetDecimals = orderstore.TONUSDTDecimals
		}
		result.Items = append(result.Items, item)
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	result.HasMore = len(result.Items) > result.Limit
	if result.HasMore {
		result.Items = result.Items[:result.Limit]
	}
	return result, nil
}
