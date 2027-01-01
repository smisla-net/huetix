package owner

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
)

type ethereumNativeReviewItem struct {
	Method        string    `json:"method"`
	Disposition   string    `json:"disposition"`
	TxID          string    `json:"tx_id"`
	EventKind     string    `json:"event_kind"`
	ReceivedAt    time.Time `json:"received_at"`
	ObservedRaw   string    `json:"observed_raw"`
	AssetDecimals int       `json:"asset_decimals"`
}

type ethereumNativeReview struct {
	Coverage string                     `json:"coverage"`
	Limit    int                        `json:"limit"`
	HasMore  bool                       `json:"has_more"`
	Items    []ethereumNativeReviewItem `json:"items"`
}

// A native transfer is one top-level transaction, not a receipt log. Its
// immutable inbox/disposition key selects this sole ordinary-native event.
// The canonical native payment event key excludes both ordinary and
// delegated effects without querying the optional delegated schema.
const ethereumNativeReviewSQL = `
SELECT i.method,d.disposition,i.tx_id,i.block_time,trunc(i.amount_raw)::text
FROM huetix_m0.eth_native_inbox i
JOIN huetix_m0.eth_native_dispositions d USING(tx_id)
JOIN huetix_m0.eth_recipients r ON (r.recipient_hex,r.project_id)=(i.recipient_hex,d.project_id)
JOIN huetix_m0.evm_address_owners eo ON (eo.address,eo.project_id)=(r.recipient_hex,r.project_id)
JOIN huetix_m0.projects p ON p.id=r.project_id
JOIN huetix_m0.eth_scan_watch w ON (w.method,w.recipient_hex)=(i.method,i.recipient_hex)
WHERE p.id=$1 AND p.owner_username=$2 AND i.tx_id=$3 AND i.method=$4
  AND i.verified AND i.disposition='verified' AND i.reason=''
  AND i.tx_type IN (0,1,2) AND i.gas_limit=21000 AND i.gas_used=21000
  AND i.sender<>i.recipient_hex AND i.block_time<=253402300799
  AND d.disposition IN ('unmatched','ambiguous') AND d.trade_id IS NULL AND d.paid_event_id IS NULL
  AND NOT w.held AND w.checked_at IS NOT NULL AND w.checked_epoch<>''
  AND w.start_height<i.block_number
  AND ((i.block_number<w.cursor_height AND i.block_time<w.native_cursor_time)
      OR (i.block_number=w.cursor_height AND i.block_time=w.native_cursor_time AND i.block_hash=w.cursor_hash))
  AND ((w.cursor_height<w.finalized_height AND w.native_cursor_time<w.finalized_time)
      OR (w.cursor_height=w.finalized_height AND w.native_cursor_time=w.finalized_time))
  AND w.finalized_height<=w.latest_height AND w.finalized_time<=w.latest_time
  AND NOT EXISTS (
    SELECT 1 FROM huetix_m0.payment_effects e
    WHERE e.event_id=$5 || ':' || i.tx_id || ':native_transfer'
  )
`

func (s *Service) readEthereumNativeReview(c *gin.Context) {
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
	// Native and token requests use the same canonical Ethereum hash grammar.
	txID, ok := parseEthereumTokenReviewTxID(c.Request.URL.RawQuery)
	if !ok {
		invalid(c)
		return
	}
	result, err := s.loadEthereumNativeReview(ctx, project, session.Admin, txID)
	if err != nil {
		unavailable(c)
		return
	}
	if authorized() {
		success(c, http.StatusOK, result)
	}
}

func (s *Service) loadEthereumNativeReview(ctx context.Context, project, admin, txID string) (ethereumNativeReview, error) {
	result := ethereumNativeReview{
		Coverage: "saved_ethereum_native_unassigned_by_tx",
		Limit:    1,
		Items:    make([]ethereumNativeReviewItem, 0, 1),
	}
	var item ethereumNativeReviewItem
	var received int64
	err := s.db.QueryRowContext(ctx, ethereumNativeReviewSQL, project, admin, txID, ethrail.Native, ethrail.Network).
		Scan(&item.Method, &item.Disposition, &item.TxID, &received, &item.ObservedRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	item.EventKind = "native_transfer"
	item.ReceivedAt = time.Unix(received, 0).UTC()
	item.AssetDecimals = 18
	result.Items = append(result.Items, item)
	return result, nil
}
