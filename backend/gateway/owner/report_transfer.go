package owner

import (
	"context"
	"database/sql"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

var (
	reportTransferHash = regexp.MustCompile(`^[0-9a-f]{64}$`)
	reportTradeID      = regexp.MustCompile(`^[A-Za-z0-9]{18}$`)
)

const reportTransferLimit = 50

const bnbTransferReport = `
SELECT trunc(n.raw_wei)::text,to_timestamp(n.block_time),NULL::bigint,
 COALESCE(d.disposition,'observed'),d.trade_id
FROM huetix_m0.bnb_observations n
LEFT JOIN huetix_m0.bnb_settlement_results d
 USING(chain_id,method,tx_hash,project_id,recipient,raw_wei)
WHERE n.tx_hash=$1 AND n.project_id=$2 AND n.chain_id=56 AND n.method=$3`

const utxoTransferReport = `
SELECT a.atoms::text,a.block_time,a.vout,
 CASE WHEN o.event_id IS NULL THEN 'observed' ELSE 'booked' END,i.trade_id
FROM huetix_utxo.observations a
JOIN huetix_utxo.invoices i USING(trade_id,network,script,atoms)
LEFT JOIN huetix_utxo.callback_outbox o USING(network,txid,vout,trade_id,project_id)
WHERE a.txid=$1 AND i.project_id=$2 AND i.method=$3
 AND a.network IN ('bitcoin:main','litecoin:main')
ORDER BY a.vout LIMIT 51`

type workspaceTransferFact struct {
	Amount     string  `json:"amount"`
	ObservedAt string  `json:"observed_at"`
	Position   *int64  `json:"position"`
	Status     string  `json:"status"`
	TradeID    *string `json:"trade_id"`
}

func (s *Service) workspaceTransfer(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	var req struct {
		Method string `json:"method"`
		Hash   string `json:"hash"`
	}
	if !decodeBounded(c, &req, 512) {
		invalid(c)
		return
	}
	if req.Method == "ton.original" {
		s.originalTONTransferInvoice(c, req.Hash)
		return
	}
	var query string
	var precision int
	hash := req.Hash
	switch req.Method {
	case "bsc.bnb":
		if !strings.HasPrefix(hash, "0x") {
			invalid(c)
			return
		}
		hash = hash[2:]
		query, precision = bnbTransferReport, 18
	case "bitcoin.btc", "litecoin.ltc":
		query, precision = utxoTransferReport, 8
	default:
		invalid(c)
		return
	}
	if !reportTransferHash.MatchString(hash) || strings.Trim(hash, "0") == "" {
		invalid(c)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, query, req.Hash, c.Param("project_id"), req.Method)
	if err != nil {
		unavailable(c)
		return
	}
	defer rows.Close()
	facts := []workspaceTransferFact{}
	hasMore := false
	for rows.Next() {
		var raw string
		var at time.Time
		var fact workspaceTransferFact
		if rows.Scan(&raw, &at, &fact.Position, &fact.Status, &fact.TradeID) != nil {
			unavailable(c)
			return
		}
		if len(facts) == reportTransferLimit {
			hasMore = true
			break
		}
		amount, ok := reportDecimal(raw, precision)
		if !ok || amount == "0" || at.IsZero() {
			unavailable(c)
			return
		}
		fact.Amount = amount
		fact.ObservedAt = at.UTC().Format(time.RFC3339Nano)
		facts = append(facts, fact)
	}
	if rows.Err() != nil || rows.Close() != nil || ctx.Err() != nil {
		unavailable(c)
		return
	}
	if s.workspaceAccess(c) {
		success(c, http.StatusOK, gin.H{"method": req.Method, "hash": req.Hash, "items": facts, "has_more": hasMore})
	}
}

// An invoice link in TON review is itself scoped evidence. No matching
// review case is required, but an arbitrary form ID never creates that link.
func (s *Service) originalTONTransferInvoice(c *gin.Context, trade string) {
	if !reportTradeID.MatchString(trade) {
		invalid(c)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	var found bool
	err := s.db.QueryRowContext(ctx, `
 SELECT EXISTS(SELECT 1 FROM huetix_m0.orders
  WHERE project_id=$1 AND trade_id=$2 AND method IN ('ton.gram','usdt.ton'))`,
		c.Param("project_id"), trade).Scan(&found)
	if err != nil {
		unavailable(c)
		return
	}
	if s.workspaceAccess(c) {
		result := ""
		if found {
			result = trade
		}
		success(c, http.StatusOK, gin.H{"trade_id": result})
	}
}

const workspaceNotificationsQuery = `
WITH invoice AS (
 SELECT 1 FROM huetix_m0.orders WHERE project_id=$1 AND trade_id=$2
 UNION ALL SELECT 1 FROM huetix_utxo.invoices WHERE project_id=$1 AND trade_id=$2
)
SELECT q.scope,q.event,q.attempts,q.sent,
 EXISTS(SELECT 1 FROM huetix_coss.preferences p
   WHERE (p.scope,p.revision)=(q.scope,q.revision) AND p.sealed IS NOT NULL
     AND p.section=CASE WHEN q.scope='' THEN 'alerts' ELSE 'telegram' END) AS current
FROM invoice LEFT JOIN (
 SELECT scope,revision,event,max(attempts) attempts,CASE WHEN bool_and(sent IS NOT NULL) THEN max(sent) END sent
 FROM huetix_coss.telegram_queue WHERE trade=$2 AND scope IN ('',$1) GROUP BY scope,revision,event
) q ON true
ORDER BY q.event,q.scope,q.revision LIMIT 101`

type workspaceNotificationFact struct {
	Scope    string  `json:"scope"`
	Event    string  `json:"event"`
	State    string  `json:"state"`
	Attempts int     `json:"attempts"`
	Sent     *string `json:"sent"`
}

func (s *Service) workspaceNotifications(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	trade := c.Param("trade")
	if !reportTradeID.MatchString(trade) {
		invalid(c)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, workspaceNotificationsQuery, c.Param("project_id"), trade)
	if err != nil {
		unavailable(c)
		return
	}
	defer rows.Close()
	facts := []workspaceNotificationFact{}
	found := false
	for rows.Next() {
		var scope, event sql.NullString
		var attempts sql.NullInt32
		var sent sql.NullTime
		var current bool
		if rows.Scan(&scope, &event, &attempts, &sent, &current) != nil || len(facts) == 100 {
			unavailable(c)
			return
		}
		found = true
		if !event.Valid {
			continue
		}
		if (event.String != "created" && event.String != "paid") || !scope.Valid || !attempts.Valid || attempts.Int32 < 0 || attempts.Int32 > 5 {
			unavailable(c)
			return
		}
		item := workspaceNotificationFact{Scope: "project", Event: event.String, Attempts: int(attempts.Int32), State: "queued"}
		if scope.String == "" {
			item.Scope = "installation"
		}
		switch {
		case sent.Valid:
			value := sent.Time.UTC().Format(time.RFC3339Nano)
			item.Sent = &value
			item.State = "sent"
		case !current:
			item.State = "inactive"
		case attempts.Int32 == 5:
			item.State = "exhausted"
		case attempts.Int32 > 0:
			item.State = "attempted"
		}
		facts = append(facts, item)
	}
	if rows.Err() != nil || rows.Close() != nil || ctx.Err() != nil {
		unavailable(c)
		return
	}
	if !s.workspaceAccess(c) {
		return
	}
	if !found {
		missing(c)
		return
	}
	success(c, http.StatusOK, gin.H{"trade_id": trade, "items": facts})
}
