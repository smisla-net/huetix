package owner

import (
	"bytes"
	"context"
	"crypto/cipher"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Poll only dedicated bots after explicit opt-in. Each command requires an authorized private chat.
func RunProjectCommands(ctx context.Context, db *sql.DB, key []byte, allowOffers bool) {
	box, err := botCipher(key)
	if err != nil {
		return
	}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		rows, err := db.QueryContext(ctx, `SELECT scope FROM huetix_coss.command_bots WHERE bot IS NOT NULL ORDER BY scope`)
		if err != nil {
			continue
		}
		var scopes []string
		for rows.Next() {
			var scope string
			if rows.Scan(&scope) == nil {
				scopes = append(scopes, scope)
			}
		}
		rows.Close()
		for _, scope := range scopes {
			if ctx.Err() != nil {
				return
			}
			pollCommands(ctx, db, box, scope, allowOffers)
		}
	}
}

type commandUpdate struct {
	ID      int64 `json:"update_id"`
	Message struct {
		Date int64  `json:"date"`
		Text string `json:"text"`
		From struct {
			ID  int64 `json:"id"`
			Bot bool  `json:"is_bot"`
		} `json:"from"`
		Chat struct {
			ID   int64  `json:"id"`
			Kind string `json:"type"`
		} `json:"chat"`
	} `json:"message"`
}

func pollCommands(ctx context.Context, db *sql.DB, box cipher.AEAD, scope string, allowOffers bool) {
	var rev, offset int64
	var changed time.Time
	var chat string
	var sealed []byte
	err := db.QueryRowContext(ctx, `SELECT b.revision,b.cursor_id,p.changed_at,p.settings->>'chat',p.sealed
 FROM huetix_coss.command_bots b JOIN huetix_coss.preferences p USING(scope,revision)
 WHERE b.scope=$1 AND p.section='telegram' AND b.bot IS NOT NULL AND p.settings->>'commands'='true'`, scope).Scan(&rev, &offset, &changed, &chat, &sealed)
	if err != nil || len(sealed) < box.Overhead() {
		return
	}
	token, err := box.Open(nil, nil, sealed, []byte(scope+":"+chat))
	if err != nil || !botKeyPattern.Match(token) {
		return
	}
	payload, _ := json.Marshal(map[string]any{"offset": offset, "limit": 20, "timeout": 0, "allowed_updates": []string{"message"}})
	req, err := http.NewRequestWithContext(ctx, "POST", "https://api.telegram.org/bot"+string(token)+"/getUpdates", bytes.NewReader(payload))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := workspaceBot.Do(req)
	if err != nil {
		return
	}
	defer res.Body.Close()
	var items struct {
		OK     bool            `json:"ok"`
		Result []commandUpdate `json:"result"`
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 512<<10)).Decode(&items) != nil || !items.OK {
		return
	}
	for _, item := range items.Result {
		if item.ID < offset || item.ID <= 0 {
			continue
		}
		claimed, err := db.ExecContext(ctx, `UPDATE huetix_coss.command_bots SET cursor_id=$3 WHERE scope=$1 AND revision=$2 AND cursor_id=$4 AND bot IS NOT NULL`, scope, rev, item.ID+1, offset)
		if err != nil {
			return
		}
		n, _ := claimed.RowsAffected()
		if n != 1 {
			return
		}
		offset = item.ID + 1
		m := item.Message
		if m.Chat.Kind != "private" || m.From.Bot || m.From.ID <= 0 || m.Chat.ID != m.From.ID || m.Date > time.Now().Unix() ||
			m.Date <= changed.Unix() || time.Since(time.Unix(m.Date, 0)) > 5*time.Minute {
			continue
		}
		command := strings.TrimSpace(m.Text)
		prefs, _, e := readPrefs(ctx, db, scope, "telegram")
		if e != nil || prefs.Revision != rev || prefs.Chat != chat || !prefs.Enabled || prefs.Paused || !prefs.Commands {
			return
		}
		parts := strings.Fields(command)
		if len(parts) == 0 {
			continue
		}
		target := strconv.FormatInt(m.From.ID, 10)
		rights := commandMember{ID: chat, Orders: true, Stats: true, Links: prefs.Links}
		var accessRev int64
		if target != chat {
			roster, at, readErr := commandAccess(ctx, db, scope, prefs)
			if readErr != nil || m.Date <= at.Unix() {
				continue
			}
			accessRev = roster.Revision
			rights = commandMember{}
			for _, member := range roster.Members {
				if member.ID == target {
					rights = member
					break
				}
			}
		}
		// Existing channel and staff grants can predate the current checkout profile.
		// Apply the route restriction after resolving either kind of grant.
		rights.Links = rights.Links && allowOffers
		filter, validOrders := parseCommandOrders(command)
		if !rights.allows(parts[0]) || (parts[0] == "/orders" && !validOrders) || (parts[0] == "/link" && len(parts) != 3) || (parts[0] != "/link" && parts[0] != "/orders" && len(parts) != 1) {
			continue
		}
		text := "Huetix"
		if rights.Orders {
			text += " · /orders [all|waiting|paid|expired|cancelled] [order ID]"
		}
		if rights.Stats {
			text += " · /stats"
		}
		if rights.Links {
			text += " · /link 10.00 usdt.bep20"
		}
		if parts[0] == "/link" {
			text = botLink(ctx, db, prefs, scope, accessRev, item.ID, parts[1], parts[2])
			if text == "" {
				text = "Huetix · /link 10.00 usdt.bep20"
			}
		}
		if parts[0] == "/orders" || parts[0] == "/stats" {
			var summary sql.NullString
			// Both branches are fixed to the project associated with this bot.
			// Status follows the same facts as the owner order index.
			if db.QueryRowContext(ctx, commandOrderSummarySQL, scope, parts[0], filter.state, filter.query).Scan(&summary) != nil {
				continue
			}
			text = fmt.Sprintf("Huetix · %s\n%s", parts[0], summary.String)
		}
		dispatchCommand(ctx, db, scope, rev, accessRev, string(token), target, text)
	}
}

// The command's optional first argument is the status; the rest is a
// literal order reference. Search is case-insensitive and never interpolated
// into SQL. A bot cannot accept a project identifier or select another project.
type commandOrderFilter struct {
	state string
	query string
}

func parseCommandOrders(command string) (commandOrderFilter, bool) {
	var filter commandOrderFilter
	if len(command) > 160 || !utf8.ValidString(command) {
		return filter, false
	}
	for _, r := range command {
		if unicode.IsControl(r) {
			return filter, false
		}
	}
	parts := strings.Fields(command)
	if len(parts) == 0 || parts[0] != "/orders" {
		return filter, false
	}
	filter.query = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(command), parts[0]))
	args := parts[1:]
	if len(args) > 0 {
		switch args[0] {
		case "all", "waiting", "paid", "expired", "cancelled":
			if args[0] != "all" {
				filter.state = args[0]
			}
			filter.query = strings.TrimSpace(strings.TrimPrefix(filter.query, args[0]))
		}
	}
	if len(filter.query) > 128 {
		return commandOrderFilter{}, false
	}
	return filter, true
}

const commandOrderSummarySQL = `
WITH recent AS (
 SELECT trade_id, external_order_id, price_usd,
  CASE WHEN status='waiting' AND expires_at<=statement_timestamp() THEN 'expired' ELSE status END AS status,
  created_at
 FROM huetix_m0.orders WHERE project_id=$1 AND price_usd IS NOT NULL
 UNION ALL
 SELECT i.trade_id,i.external_order_id,i.price_usd,
  CASE WHEN b.event_id IS NOT NULL THEN 'paid'
   WHEN c.height>=i.last_eligible_height AND NOT EXISTS (
    SELECT FROM huetix_utxo.observations v WHERE v.trade_id=i.trade_id AND v.height>i.after_height AND v.height<=i.last_eligible_height)
   THEN 'expired' ELSE 'waiting' END,
  i.created_at
 FROM huetix_utxo.invoices i
 LEFT JOIN huetix_utxo.cursor c ON c.network=i.network
 LEFT JOIN huetix_utxo.callback_outbox b ON b.trade_id=i.trade_id AND b.project_id=i.project_id
 WHERE i.project_id=$1 AND i.network IN ('bitcoin:main','litecoin:main')
)
SELECT CASE WHEN $2='/orders' THEN coalesce((
 SELECT string_agg(trade_id||' · '||price_usd::text||' USD · '||status,chr(10) ORDER BY created_at DESC,trade_id DESC)
 FROM (SELECT * FROM recent
       WHERE ($3='' OR status=$3)
         AND ($4='' OR strpos(lower(trade_id),lower($4))>0 OR strpos(lower(external_order_id),lower($4))>0)
       ORDER BY created_at DESC,trade_id DESC LIMIT 5) x),'No matching orders')
 ELSE (SELECT '24 h · USD · '||count(*)::text||' / paid '||(count(*) FILTER(WHERE status='paid'))::text
       FROM recent WHERE created_at>=statement_timestamp()-interval '24 hours') END`

// Serialize dispatch with revocation and bot replacement. The deadline also
// bounds how long a slow Telegram request can delay the owner editor.
func dispatchCommand(ctx context.Context, db *sql.DB, scope string, rev, accessRev int64, token, target, text string) {
	bounded, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	tx, err := db.BeginTx(bounded, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	var locked int64
	if tx.QueryRowContext(bounded, `SELECT revision FROM huetix_coss.preferences
 WHERE scope=$1 AND section='telegram' AND revision=$2 AND sealed IS NOT NULL FOR SHARE`, scope, rev).Scan(&locked) != nil {
		return
	}
	if tx.QueryRowContext(bounded, `SELECT revision FROM huetix_coss.command_bots
 WHERE scope=$1 AND revision=$2 AND bot IS NOT NULL FOR SHARE`, scope, rev).Scan(&locked) != nil {
		return
	}
	if accessRev != 0 && tx.QueryRowContext(bounded, `SELECT revision FROM huetix_coss.preferences
 WHERE scope=$1 AND section='command-access-v1' AND revision=$2 FOR SHARE`, scope, accessRev).Scan(&locked) != nil {
		return
	}
	sendBot(bounded, workspaceBot, token, target, text)
}
