package owner

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
)

type bscUSDTUnassignedReviewItem struct {
	Method            string    `json:"method"`
	Disposition       string    `json:"disposition"`
	TxID              string    `json:"tx_id"`
	ReceiptLogOrdinal uint64    `json:"receipt_log_ordinal"`
	ReceivedAt        time.Time `json:"received_at"`
	ObservedRaw       string    `json:"observed_raw"`
	AssetDecimals     int       `json:"asset_decimals"`
}

type bscUSDTUnassignedReview struct {
	Coverage string                        `json:"coverage"`
	Limit    int                           `json:"limit"`
	HasMore  bool                          `json:"has_more"`
	Items    []bscUSDTUnassignedReviewItem `json:"items"`
}

// Settlement deliberately leaves the order and project empty for these two
// outcomes. Rebind the exact saved log to its immutable BSC assignment and
// its independent EVM owner row in the same snapshot as project authorization.
// A project's current address does not authorize an old or foreign log.
const bscUSDTUnassignedReviewSQL = `
SELECT d.disposition,i.ordinal,i.block_time,trunc(i.raw_amount)::text
FROM huetix_m0.inbox i
JOIN huetix_m0.settlement_results d USING(chain_id,tx_hash,ordinal)
JOIN huetix_m0.recipients r ON r.address=i.recipient
JOIN huetix_m0.evm_address_owners e ON (e.address,e.project_id)=(r.address,r.project_id)
JOIN huetix_m0.projects p ON p.id=r.project_id
JOIN huetix_m0.scan_cursors c ON c.recipient=r.address
WHERE i.chain_id=56 AND i.tx_hash=$3 AND i.contract=$4
  AND p.id=$1 AND p.owner_username=$2
  AND d.disposition IN ('unmatched','ambiguous')
  AND d.project_id IS NULL AND d.trade_id IS NULL AND d.paid_event_id IS NULL
  AND i.state='review' AND NOT i.incident AND c.checked AND NOT c.incident
  AND r.start_height>0 AND i.block_height BETWEEN r.start_height AND c.height
  AND (c.gap_from IS NULL OR c.gap_from>i.block_height)
  AND i.block_time BETWEEN 1 AND 253402300798
  AND i.block_time>=extract(epoch FROM r.created_at)
  AND i.block_hash ~ '^0x[0-9a-f]{64}$' AND i.block_hash <> '0x'||repeat('0',64)
  AND (i.block_height<c.height OR i.block_hash=c.block_hash)
  AND i.ordinal BETWEEN 0 AND 4294967295
  AND i.raw_amount BETWEEN 1 AND 115792089237316195423570985008687907853269984665640564039457584007913129639935
  AND NOT EXISTS (
    SELECT 1 FROM huetix_m0.payment_effects f
    WHERE (f.chain_id,f.tx_hash,f.ordinal)=(i.chain_id,i.tx_hash,i.ordinal)
  )
ORDER BY i.ordinal
LIMIT $5
`

func (s *Service) readBSCUSDTUnassignedReview(c *gin.Context) {
	ctx, stop := context.WithTimeout(c.Request.Context(), 1500*time.Millisecond)
	defer stop()
	project := c.Param("project_id")
	authorize := func() bool {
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
	if !authorize() {
		return
	}
	session, ok := s.session(c.Request, true)
	if !ok {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	// Both BSC exact-receipt reads have the same strict hash wire.
	txID, ok := parseBSCUSDCReviewTxID(c.Request.URL.RawQuery)
	if !ok || c.Request.ContentLength != 0 || len(c.Request.TransferEncoding) != 0 {
		invalid(c)
		return
	}
	result, err := s.loadBSCUSDTUnassignedReview(ctx, project, session.Admin, txID)
	if !authorize() {
		return
	}
	// The final project check can itself wait on SQL after looking up the
	// local owner session. Revalidate the exact session before releasing data.
	if live, ok := s.session(c.Request, true); !ok || live != session {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	if err != nil || ctx.Err() != nil {
		unavailable(c)
		return
	}
	success(c, http.StatusOK, result)
}

func (s *Service) loadBSCUSDTUnassignedReview(ctx context.Context, project, admin, txID string) (bscUSDTUnassignedReview, error) {
	result := bscUSDTUnassignedReview{
		Coverage: "saved_bsc_usdt_unassigned_by_tx",
		Limit:    bscUSDTReviewLimit,
		Items:    make([]bscUSDTUnassignedReviewItem, 0),
	}
	rows, err := s.db.QueryContext(ctx, bscUSDTUnassignedReviewSQL, project, admin, txID, scanner.USDT, result.Limit+1)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		item := bscUSDTUnassignedReviewItem{Method: "usdt.bep20", TxID: txID, AssetDecimals: 18}
		var blockTime int64
		if err := rows.Scan(&item.Disposition, &item.ReceiptLogOrdinal, &blockTime, &item.ObservedRaw); err != nil {
			return result, err
		}
		item.ReceivedAt = time.Unix(blockTime, 0).UTC()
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
