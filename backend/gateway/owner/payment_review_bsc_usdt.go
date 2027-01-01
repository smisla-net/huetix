package owner

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
)

const bscUSDTReviewLimit = 50

type bscUSDTReviewItem struct {
	TradeID       string    `json:"trade_id"`
	Method        string    `json:"method"`
	Disposition   string    `json:"disposition"`
	TxHash        string    `json:"tx_hash"`
	LogOrdinal    uint32    `json:"receipt_log_ordinal"`
	ReceivedAt    time.Time `json:"received_at"`
	ExpectedRaw   string    `json:"expected_raw"`
	ObservedRaw   string    `json:"observed_raw"`
	AssetDecimals int       `json:"asset_decimals"`
}

type bscUSDTReview struct {
	Coverage string              `json:"coverage"`
	Limit    int                 `json:"limit"`
	HasMore  bool                `json:"has_more"`
	Items    []bscUSDTReviewItem `json:"items"`
}

// Settlement's nonbooked links do not have an order FK. Reconstruct only the
// exact stock cent-policy match and exclude any prior use of this amount for
// that address. An original booked effect must be a distinct complete receipt
// log identity; several events can share one tx hash.
const bscUSDTReviewBaseSQL = `
SELECT o.trade_id, d.disposition, i.tx_hash, i.ordinal, i.block_time,
       trunc(o.payable_raw)::text, trunc(i.raw_amount)::text
FROM huetix_m0.projects p
JOIN huetix_m0.recipients r ON r.project_id=p.id
JOIN huetix_m0.scan_cursors c ON c.recipient=r.address AND c.checked AND NOT c.incident
JOIN huetix_m0.inbox i ON i.recipient=r.address AND i.chain_id=56 AND i.contract=$3
JOIN huetix_m0.settlement_results d ON (d.chain_id,d.tx_hash,d.ordinal)=(i.chain_id,i.tx_hash,i.ordinal)
  AND d.project_id=p.id
JOIN huetix_m0.orders o ON (o.trade_id,o.project_id,o.chain_id,o.token_contract,o.recipient,o.payable_raw)=
    (d.trade_id,p.id,i.chain_id,i.contract,i.recipient,i.raw_amount)
WHERE p.id=$1 AND p.owner_username=$2
  AND i.state='review' AND NOT i.incident AND i.raw_amount>0 AND d.paid_event_id IS NULL
  AND i.block_height BETWEEN o.start_height AND c.height AND o.start_height>0
  AND i.block_time BETWEEN 1 AND 253402300798 AND i.ordinal BETWEEN 0 AND 4294967295
  AND i.tx_hash ~ '^0x[0-9a-f]{64}$' AND i.tx_hash <> '0x'||repeat('0',64)
  AND o.method='usdt.bep20' AND o.amount_policy='m0-usdt-cent-allocation-v1'
  AND i.block_time>=extract(epoch FROM o.created_at) AND i.block_time<extract(epoch FROM o.expires_at)
  AND NOT EXISTS (
    SELECT 1 FROM huetix_m0.orders earlier
    WHERE (earlier.project_id,earlier.chain_id,earlier.token_contract,earlier.recipient,earlier.payable_raw)=
      (o.project_id,o.chain_id,o.token_contract,o.recipient,o.payable_raw)
      AND earlier.trade_id<>o.trade_id AND earlier.created_at<to_timestamp(i.block_time)+interval '1 second'
  )
  AND NOT EXISTS (
    SELECT 1 FROM huetix_m0.payment_effects covered
    WHERE (covered.chain_id,covered.tx_hash,covered.ordinal)=(i.chain_id,i.tx_hash,i.ordinal)
  )
  AND (
    (d.disposition='cancelled_order' AND o.status='cancelled'
      AND NOT EXISTS (SELECT 1 FROM huetix_m0.payment_effects impossible WHERE impossible.trade_id=o.trade_id))
    OR
    (d.disposition='already_paid' AND o.status='paid' AND EXISTS (
      SELECT 1 FROM huetix_m0.payment_effects prior
      JOIN huetix_m0.inbox original
        ON (original.chain_id,original.tx_hash,original.ordinal)=(prior.chain_id,prior.tx_hash,prior.ordinal)
      JOIN huetix_m0.settlement_results booked
        ON (booked.chain_id,booked.tx_hash,booked.ordinal,booked.project_id,booked.trade_id,booked.paid_event_id)=
           (prior.chain_id,prior.tx_hash,prior.ordinal,p.id,o.trade_id,prior.event_id)
      WHERE (prior.project_id,prior.trade_id,prior.chain_id)=(p.id,o.trade_id,i.chain_id)
        AND (original.tx_hash,original.ordinal)<>(i.tx_hash,i.ordinal)
        AND (original.contract,original.recipient,original.raw_amount)=(o.token_contract,o.recipient,o.payable_raw)
        AND original.state='settled' AND NOT original.incident AND booked.disposition='booked'
        AND original.block_height BETWEEN o.start_height AND c.height
        AND original.block_time>=extract(epoch FROM o.created_at) AND original.block_time<extract(epoch FROM o.expires_at)
        AND original.ordinal BETWEEN 0 AND 4294967295 AND original.tx_hash ~ '^0x[0-9a-f]{64}$'
        AND original.tx_hash <> '0x'||repeat('0',64)
    ))
  )
`

const bscUSDTReviewOrderSQL = `
ORDER BY i.block_time DESC,i.block_height DESC,i.tx_index DESC,i.ordinal DESC,i.tx_hash
LIMIT $4
`

const bscUSDTReviewSQL = bscUSDTReviewBaseSQL + bscUSDTReviewOrderSQL
const bscUSDTReviewByTxSQL = bscUSDTReviewBaseSQL + `
  AND i.tx_hash=$5 AND o.trade_id ~ '^[A-Za-z0-9]{18}$'
` + bscUSDTReviewOrderSQL

// Preserve the original no-query list. The exact selection accepts only
// one bounded, unescaped hash and does not strip any first-use predicates.
func validateBSCUSDTReviewQuery(c *gin.Context) {
	r := c.Request
	_, exact := parseBSCUSDCReviewTxID(r.URL.RawQuery)
	if r.URL.ForceQuery || r.ContentLength != 0 || len(r.TransferEncoding) != 0 ||
		(r.URL.RawQuery != "" && !exact) {
		c.Abort()
		invalid(c)
		return
	}
	c.Next()
}

func (s *Service) readBSCUSDTPaymentReview(c *gin.Context) {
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
	txID, _ := parseBSCUSDCReviewTxID(c.Request.URL.RawQuery)
	data, err := s.loadBSCUSDTPaymentReview(ctx, project, session.Admin, txID)
	if err != nil {
		unavailable(c)
		return
	}
	if authorized() {
		success(c, http.StatusOK, data)
	}
}

func (s *Service) loadBSCUSDTPaymentReview(ctx context.Context, project, admin, txID string) (bscUSDTReview, error) {
	data := bscUSDTReview{
		Coverage: "saved_first_use_bsc_usdt_review",
		Limit:    bscUSDTReviewLimit,
		Items:    make([]bscUSDTReviewItem, 0),
	}
	query := bscUSDTReviewSQL
	args := []any{project, admin, scanner.USDT, bscUSDTReviewLimit + 1}
	if txID != "" {
		query = bscUSDTReviewByTxSQL
		args = append(args, txID)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return data, err
	}
	defer rows.Close()
	for rows.Next() {
		var item bscUSDTReviewItem
		var timestamp int64
		if err := rows.Scan(&item.TradeID, &item.Disposition, &item.TxHash, &item.LogOrdinal, &timestamp, &item.ExpectedRaw, &item.ObservedRaw); err != nil {
			return data, err
		}
		item.ReceivedAt = time.Unix(timestamp, 0).UTC()
		item.Method = "usdt.bep20"
		item.AssetDecimals = 18
		data.Items = append(data.Items, item)
	}
	if err := rows.Err(); err != nil {
		return data, err
	}
	data.HasMore = len(data.Items) > data.Limit
	if data.HasMore {
		data.Items = data.Items[:data.Limit]
	}
	return data, nil
}
