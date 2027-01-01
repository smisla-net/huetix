package owner

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/tronrail"
)

const tronPaymentReviewLimit = 50

type tronPaymentReviewItem struct {
	Method        string    `json:"method"`
	Disposition   string    `json:"disposition"`
	TxID          string    `json:"tx_id"`
	EventKind     string    `json:"event_kind"`
	EventIndex    int       `json:"event_index"`
	ReceivedAt    time.Time `json:"received_at"`
	ObservedRaw   string    `json:"observed_raw"`
	AssetDecimals int       `json:"asset_decimals"`
}

type tronPaymentReview struct {
	Coverage string                  `json:"coverage"`
	Limit    int                     `json:"limit"`
	HasMore  bool                    `json:"has_more"`
	Items    []tronPaymentReviewItem `json:"items"`
}

// One exact transaction uses the (network,tx_id) prefix of both event PKs.
// The tx ID is a selector only. Require each original event's own receipt
// ordinal, permanent recipient/project and immutable unassigned disposition.
const tronPaymentReviewSQL = `
SELECT i.method,d.disposition,i.tx_id,i.event_kind,i.event_index,i.block_time_ms,
       trunc(i.amount_raw)::text
FROM huetix_m0.tron_inbox i
JOIN huetix_m0.tron_dispositions d USING(network,tx_id,event_kind,event_index)
JOIN huetix_m0.tron_recipients r ON (r.recipient_hex,r.project_id)=(i.recipient_hex,d.project_id)
JOIN huetix_m0.projects p ON p.id=r.project_id
JOIN huetix_m0.tron_receipt_jobs j ON (j.method,j.recipient_hex,j.tx_id)=(i.method,i.recipient_hex,i.tx_id)
JOIN huetix_m0.tron_scan_watch w ON (w.method,w.recipient_hex)=(i.method,i.recipient_hex)
WHERE p.id=$1 AND p.owner_username=$2 AND i.network=$3 AND i.tx_id=$4
  AND d.disposition IN ('unmatched','ambiguous') AND d.trade_id IS NULL AND d.paid_event_id IS NULL
  AND i.source_profile='trongrid-account-solidified-v1'
  AND ((i.method=$5 AND i.event_kind='trc20_log') OR
       (i.method=$6 AND i.event_kind='native_transfer' AND i.event_index=0))
  AND j.state='verified' AND j.checked_at IS NOT NULL AND j.reason='' AND j.last_error=''
  AND octet_length(j.result_hash)=32 AND j.check_time_ms=i.block_time_ms AND j.windows @> i.block_time_ms
  AND EXISTS (SELECT FROM huetix_m0.tron_scan_health h WHERE h.singleton AND NOT h.held)
  AND NOT w.held AND i.block_number>w.start_height
  AND i.block_time_ms BETWEEN w.start_ms AND 253402300799999
  AND NOT EXISTS (
    SELECT 1 FROM huetix_m0.tron_scan_incidents x
    WHERE (x.method,x.recipient_hex,x.tx_id)=(i.method,i.recipient_hex,i.tx_id)
  )
  AND NOT EXISTS (
    SELECT 1 FROM huetix_m0.payment_effects e
    WHERE (e.tron_network,e.tron_tx_id,e.tron_event_kind,e.tron_event_index)=
          (i.network,i.tx_id,i.event_kind,i.event_index)
  )
ORDER BY i.event_kind,i.event_index
LIMIT $7
`

// Canonical, unescaped single selector. Never accept duplicate parameters,
// shortened user input, separators, encoded controls, or a different scope.
func parseTRONReviewTxID(raw string) (string, bool) {
	v, ok := strings.CutPrefix(raw, "tx_id=")
	if !ok || len(v) != 64 {
		return "", false
	}
	for i := range len(v) {
		b := v[i]
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F') {
			return "", false
		}
	}
	return strings.ToLower(v), true
}

func (s *Service) readTRONPaymentReview(c *gin.Context) {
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
	txID, ok := parseTRONReviewTxID(c.Request.URL.RawQuery)
	if !ok {
		invalid(c)
		return
	}
	result, err := s.loadTRONPaymentReview(ctx, project, session.Admin, txID)
	if err != nil {
		unavailable(c)
		return
	}
	if authorized() {
		success(c, http.StatusOK, result)
	}
}

func (s *Service) loadTRONPaymentReview(ctx context.Context, project, admin, txID string) (tronPaymentReview, error) {
	result := tronPaymentReview{
		Coverage: "saved_tron_unassigned_by_tx",
		Limit:    tronPaymentReviewLimit,
		Items:    make([]tronPaymentReviewItem, 0),
	}
	rows, err := s.db.QueryContext(ctx, tronPaymentReviewSQL, project, admin, tronrail.Network,
		txID, tronrail.USDT, tronrail.TRX, tronPaymentReviewLimit+1)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var item tronPaymentReviewItem
		var receivedMS int64
		if err := rows.Scan(&item.Method, &item.Disposition, &item.TxID, &item.EventKind, &item.EventIndex,
			&receivedMS, &item.ObservedRaw); err != nil {
			return result, err
		}
		item.ReceivedAt = time.UnixMilli(receivedMS).UTC()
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
