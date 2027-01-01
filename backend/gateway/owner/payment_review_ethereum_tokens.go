package owner

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
)

const ethereumTokenReviewLimit = 50

type ethereumTokenReviewItem struct {
	Method        string    `json:"method"`
	Disposition   string    `json:"disposition"`
	TxID          string    `json:"tx_id"`
	EventKind     string    `json:"event_kind"`
	EventIndex    int       `json:"event_index"`
	ReceivedAt    time.Time `json:"received_at"`
	ObservedRaw   string    `json:"observed_raw"`
	AssetDecimals int       `json:"asset_decimals"`
}

type ethereumTokenReview struct {
	Coverage string                    `json:"coverage"`
	Limit    int                       `json:"limit"`
	HasMore  bool                      `json:"has_more"`
	Items    []ethereumTokenReviewItem `json:"items"`
}

// The full event key distinguishes multiple log positions in the same
// verified receipt. The original match may be unassigned, but the receiving
// address is exclusive to its historical project in both owner tables.
const ethereumTokenReviewSQL = `
SELECT i.method,d.disposition,i.tx_id,i.event_kind,i.event_index,i.block_time,trunc(i.amount_raw)::text
FROM huetix_m0.eth_inbox i
JOIN huetix_m0.eth_dispositions d USING(network,tx_id,event_kind,event_index)
JOIN huetix_m0.eth_recipients r ON (r.recipient_hex,r.project_id)=(i.recipient_hex,d.project_id)
JOIN huetix_m0.evm_address_owners eo ON (eo.address,eo.project_id)=(r.recipient_hex,r.project_id)
JOIN huetix_m0.projects p ON p.id=r.project_id
JOIN huetix_m0.eth_scan_watch w ON (w.method,w.recipient_hex)=(i.method,i.recipient_hex)
WHERE p.id=$1 AND p.owner_username=$2 AND i.network=$3 AND i.tx_id=$4 AND i.event_kind='erc20_log'
  AND d.disposition IN ('unmatched','ambiguous') AND d.trade_id IS NULL AND d.paid_event_id IS NULL
  AND (i.method,i.contract) IN (($5,$6),($7,$8))
  AND i.event_index<=i.log_index AND i.block_time<=253402300799
  AND NOT w.held AND w.checked_at IS NOT NULL AND w.checked_epoch<>''
  AND w.start_height<i.block_number AND i.block_number<=w.cursor_height
  AND w.cursor_height<=w.finalized_height AND w.finalized_height<=w.latest_height
  AND w.latest_time>=w.finalized_time
  AND ((i.block_number<w.finalized_height AND i.block_time<w.finalized_time)
      OR (i.block_number=w.finalized_height AND i.block_time=w.finalized_time))
  AND (i.block_number<w.cursor_height OR i.block_hash=w.cursor_hash)
  AND NOT EXISTS (
    SELECT 1 FROM huetix_m0.payment_effects e
    WHERE (e.eth_network,e.eth_tx_id,e.eth_event_kind,e.eth_event_index)=
          (i.network,i.tx_id,i.event_kind,i.event_index)
  )
ORDER BY i.event_index
LIMIT $9
`

// Require exactly one full, unescaped transaction ID. The prefix is
// canonical; case of the 64 hexadecimal characters is insensitive.
func parseEthereumTokenReviewTxID(raw string) (string, bool) {
	v, ok := strings.CutPrefix(raw, "tx_id=0x")
	if !ok || len(v) != 64 {
		return "", false
	}
	for i := range len(v) {
		b := v[i]
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F') {
			return "", false
		}
	}
	return "0x" + strings.ToLower(v), true
}

func (s *Service) readEthereumTokenReview(c *gin.Context) {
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
	txID, ok := parseEthereumTokenReviewTxID(c.Request.URL.RawQuery)
	if !ok {
		invalid(c)
		return
	}
	result, err := s.loadEthereumTokenReview(ctx, project, session.Admin, txID)
	if err != nil {
		unavailable(c)
		return
	}
	if authorized() {
		success(c, http.StatusOK, result)
	}
}

func (s *Service) loadEthereumTokenReview(ctx context.Context, project, admin, txID string) (ethereumTokenReview, error) {
	result := ethereumTokenReview{
		Coverage: "saved_ethereum_token_unassigned_by_tx",
		Limit:    ethereumTokenReviewLimit,
		Items:    make([]ethereumTokenReviewItem, 0),
	}
	rows, err := s.db.QueryContext(ctx, ethereumTokenReviewSQL, project, admin, ethrail.Network, txID,
		ethrail.USDT, ethrail.USDTContract, ethrail.USDC, ethrail.USDCContract, ethereumTokenReviewLimit+1)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var item ethereumTokenReviewItem
		var receivedSeconds int64
		if err := rows.Scan(&item.Method, &item.Disposition, &item.TxID, &item.EventKind, &item.EventIndex,
			&receivedSeconds, &item.ObservedRaw); err != nil {
			return result, err
		}
		item.ReceivedAt = time.Unix(receivedSeconds, 0).UTC()
		item.AssetDecimals = 6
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
