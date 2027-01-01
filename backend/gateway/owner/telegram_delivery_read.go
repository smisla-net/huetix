package owner

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/telegramsettings"
)

var telegramDeliveryTradeID = regexp.MustCompile("^[A-Za-z0-9]{18}$")
var errTelegramDeliveryEvidence = errors.New("inconsistent saved project Telegram delivery")

// TelegramProjectDeliveryView describes only the original captured event.
// Capture, a send attempt and a durable Bot API ACK are separate facts.
type TelegramProjectDeliveryView struct {
	Event                string `json:"event"`
	Captured             int    `json:"captured"`
	IntentOnly           int    `json:"intent_only"`
	Pending              int    `json:"pending"`
	Leased               int    `json:"leased"`
	Sending              int    `json:"sending"`
	Retry                int    `json:"retry"`
	Unknown              int    `json:"unknown"`
	ProviderAcknowledged int    `json:"provider_acknowledged"`
	Failed               int    `json:"failed"`
	Revoked              int    `json:"revoked"`
	ExpiredLeases        int    `json:"expired_leases"`
}

type TelegramProjectDeliveryRead func(ctx context.Context, project, actor, trade, event string) (TelegramProjectDeliveryView, error)

// Keep the event/order reference preimages identical to the stock immutable
// notificationcapture/schema.sql producer. The project and trade ownership
// check and both exact-key lookups share one SQL statement snapshot. The 17th
// intent is an inconsistency, never a truncated result.
const telegramProjectDeliveryReadSQL = `
WITH scope AS MATERIALIZED (
  SELECT p.id,o.trade_id,o.method,o.payable_raw
  FROM huetix_m0.projects p
  JOIN huetix_m0.orders o ON o.project_id=p.id
  WHERE p.id=$1 AND p.owner_username=$2 AND o.trade_id=$3
)
SELECT d.state,d.ack,d.expired
FROM scope s
CROSS JOIN LATERAL (
  SELECT i.project_id,i.event_ref,i.destination_id FROM huetix_notify.project_intents i
  WHERE i.project_id=s.id
    AND i.event_ref='EV-'||left(encode(sha256(convert_to(json_build_array('huetix.event.v1',s.id,s.trade_id,$4::text)::text,'UTF8')),'hex'),32)
    AND i.order_ref='HX-'||left(encode(sha256(convert_to(json_build_array('huetix.order.v1',s.id,s.trade_id)::text,'UTF8')),'hex'),32)
    AND i.event_kind=$4 AND (i.method,i.amount_raw)=(s.method,s.payable_raw)
  LIMIT $5
) i
LEFT JOIN LATERAL (
  SELECT d.state,coalesce(d.telegram_message_id>0 AND d.reason='telegram_ack',false) AS ack,
    coalesce(d.state IN ('leased','sending') AND d.lease_until<=statement_timestamp(),false) AS expired
  FROM huetix_notify.project_delivery d
  WHERE (d.project_id,d.event_ref,d.destination_id)=(i.project_id,i.event_ref,i.destination_id)
  LIMIT 1
) d ON true
`

// NewTelegramProjectDeliveryReadPG binds the existing optional runtime's
// already-authorized DB. It is not an installer or a transport health probe.
func NewTelegramProjectDeliveryReadPG(db *sql.DB) TelegramProjectDeliveryRead {
	return func(ctx context.Context, project, actor, trade, event string) (TelegramProjectDeliveryView, error) {
		result := TelegramProjectDeliveryView{Event: event}
		rows, err := db.QueryContext(ctx, telegramProjectDeliveryReadSQL, project, actor, trade, event, telegramsettings.MaxRoutes+1)
		if err != nil {
			return result, err
		}
		defer rows.Close()
		for rows.Next() {
			var state sql.NullString
			var ack, expired sql.NullBool
			if err := rows.Scan(&state, &ack, &expired); err != nil {
				return result, err
			}
			result.Captured++
			if result.Captured > telegramsettings.MaxRoutes {
				return result, errTelegramDeliveryEvidence
			}
			if !state.Valid {
				if ack.Valid || expired.Valid {
					return result, errTelegramDeliveryEvidence
				}
				result.IntentOnly++
				continue
			}
			if !ack.Valid || !expired.Valid || ack.Bool != (state.String == "delivered") {
				return result, errTelegramDeliveryEvidence
			}
			if expired.Bool {
				result.ExpiredLeases++
			}
			switch state.String {
			case "pending":
				result.Pending++
			case "leased":
				result.Leased++
			case "sending":
				result.Sending++
			case "retry":
				result.Retry++
			case "unknown":
				result.Unknown++
			case "delivered":
				result.ProviderAcknowledged++
			case "failed":
				result.Failed++
			case "revoked":
				result.Revoked++
			default:
				return result, errTelegramDeliveryEvidence
			}
		}
		return result, rows.Err()
	}
}

func (s *Service) readTelegramProjectDelivery(c *gin.Context) {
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
	before, ok := s.session(c.Request, true)
	if !ok {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	trade, event := c.Param("trade_id"), c.Param("event_kind")
	if !telegramDeliveryTradeID.MatchString(trade) || (event != telegramsettings.InvoiceCreated && event != telegramsettings.PaymentConfirmed) ||
		c.Request.ContentLength != 0 || len(c.Request.TransferEncoding) != 0 {
		invalid(c)
		return
	}
	result, err := s.config.Telegram.DeliveryRead(ctx, project, before.Admin, trade, event)
	if !authorize() {
		return
	}
	// The last project check can wait on SQL after its local session check.
	if after, live := s.session(c.Request, true); !live || after != before {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	if err != nil || ctx.Err() != nil {
		unavailable(c)
		return
	}
	success(c, http.StatusOK, result)
}
