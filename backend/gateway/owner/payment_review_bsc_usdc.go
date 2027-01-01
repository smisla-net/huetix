package owner

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

const bscUSDCReviewLimit = 50

var errBSCUSDCReviewEvidence = errors.New("inconsistent saved BSC USDC review evidence")

type bscUSDCReviewItem struct {
	Method            string    `json:"method"`
	Disposition       string    `json:"disposition"`
	TxID              string    `json:"tx_id"`
	ReceiptLogOrdinal uint64    `json:"receipt_log_ordinal"`
	ReceivedAt        time.Time `json:"received_at"`
	ObservedRaw       string    `json:"observed_raw"`
	AssetDecimals     int       `json:"asset_decimals"`
}

type bscUSDCReview struct {
	Coverage string              `json:"coverage"`
	Limit    int                 `json:"limit"`
	HasMore  bool                `json:"has_more"`
	Items    []bscUSDCReviewItem `json:"items"`
}

// A staged candidate alone cannot support review. Unmatched/ambiguous stock
// results carry no project/order link; bind the actual immutable receiving
// project through its own staged rows, watch and exclusive address instead.
// The exact promoted twin and shared settlement key distinguish logs in one
// receipt, even when another position booked an effect for another project.
const bscUSDCReviewSQL = `
SELECT d.disposition,u.tx_hash,u.ordinal,u.block_time,trunc(u.raw_amount)::text,u.event_id
FROM huetix_m0.usdc_inbox u
JOIN huetix_m0.inbox i ON (i.chain_id,i.tx_hash,i.ordinal)=(u.chain_id,u.tx_hash,u.ordinal)
  AND (i.contract,i.topics,i.data,i.sender,i.recipient,i.raw_amount,i.block_hash,i.block_height,i.block_time,i.tx_index,i.global_index)
     =(u.contract,u.topics,u.data,u.sender,u.recipient,u.raw_amount,u.block_hash,u.block_height,u.block_time,u.tx_index,u.global_index)
JOIN huetix_m0.settlement_results d ON (d.chain_id,d.tx_hash,d.ordinal)=(u.chain_id,u.tx_hash,u.ordinal)
JOIN huetix_m0.usdc_scan_cursors c ON (c.project_id,c.recipient)=(u.project_id,u.recipient)
JOIN huetix_m0.recipients r ON (r.project_id,r.address)=(u.project_id,u.recipient)
JOIN huetix_m0.projects p ON p.id=r.project_id
WHERE u.chain_id=56 AND u.tx_hash=$3 AND u.contract=$4
  AND u.project_id=$1 AND p.owner_username=$2
  AND d.disposition IN ('unmatched','ambiguous')
  AND d.project_id IS NULL AND d.trade_id IS NULL AND d.paid_event_id IS NULL
  AND i.state='usdc_recorded' AND NOT i.incident AND NOT u.incident
  AND c.checked AND NOT c.incident
  AND u.raw_amount>0 AND u.block_time BETWEEN 1 AND 253402300798
  AND u.block_height BETWEEN c.start_height AND c.height
  AND u.block_time<=c.block_time
  AND (u.block_height<c.height OR (u.block_hash,u.block_time)=(c.block_hash,c.block_time))
  AND NOT EXISTS (SELECT 1 FROM huetix_m0.payment_effects e
                  WHERE (e.chain_id,e.tx_hash,e.ordinal)=(u.chain_id,u.tx_hash,u.ordinal))
  AND NOT EXISTS (SELECT 1 FROM huetix_m0.callback_outbox b WHERE b.event_id=u.event_id)
ORDER BY u.ordinal
LIMIT $5
`

func parseBSCUSDCReviewTxID(raw string) (string, bool) {
	v, ok := strings.CutPrefix(raw, "tx_id=0x")
	if !ok || len(v) != 64 || strings.Trim(v, "0") == "" {
		return "", false
	}
	if _, err := hex.DecodeString(v); err != nil {
		return "", false
	}
	return "0x" + strings.ToLower(v), true
}

func (s *Service) readBSCUSDCPaymentReview(c *gin.Context) {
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
	txID, ok := parseBSCUSDCReviewTxID(c.Request.URL.RawQuery)
	if !ok || c.Request.ContentLength != 0 || len(c.Request.TransferEncoding) != 0 {
		invalid(c)
		return
	}
	data, err := s.loadBSCUSDCReview(ctx, project, session.Admin, txID)
	if !authorize() {
		return
	}
	if err != nil || ctx.Err() != nil {
		unavailable(c)
		return
	}
	success(c, http.StatusOK, data)
}

func (s *Service) loadBSCUSDCReview(ctx context.Context, project, admin, txID string) (bscUSDCReview, error) {
	out := bscUSDCReview{
		Coverage: "saved_bsc_usdc_unassigned_by_tx",
		Limit:    bscUSDCReviewLimit,
		Items:    make([]bscUSDCReviewItem, 0),
	}
	rows, err := s.db.QueryContext(ctx, bscUSDCReviewSQL, project, admin, txID, usdcstore.Contract, bscUSDCReviewLimit+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var item bscUSDCReviewItem
		var epoch int64
		var savedID string
		if err := rows.Scan(&item.Disposition, &item.TxID, &item.ReceiptLogOrdinal, &epoch, &item.ObservedRaw, &savedID); err != nil {
			return out, err
		}
		eventID, err := (settlement.Key{ChainID: settlement.ChainID, TxHash: item.TxID, Ordinal: item.ReceiptLogOrdinal}).ID()
		if err != nil || item.TxID != txID || eventID != savedID {
			return out, errBSCUSDCReviewEvidence
		}
		item.Method = usdcstore.Method
		item.AssetDecimals = usdcstore.Decimals
		item.ReceivedAt = time.Unix(epoch, 0).UTC()
		out.Items = append(out.Items, item)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	out.HasMore = len(out.Items) > bscUSDCReviewLimit
	if out.HasMore {
		out.Items = out.Items[:bscUSDCReviewLimit]
	}
	return out, nil
}
