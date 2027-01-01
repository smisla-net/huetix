package owner

import (
	"context"
	"crypto/cipher"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

type ChannelOptions struct {
	Topic      string   `json:"topic,omitempty"`
	Delay      int      `json:"delay,omitempty"`
	Locale     string   `json:"locale,omitempty"`
	Down       bool     `json:"down,omitempty"`
	Partial    bool     `json:"partial,omitempty"`
	Restored   bool     `json:"restored,omitempty"`
	Paused     bool     `json:"paused,omitempty"`
	Links      bool     `json:"links,omitempty"`
	Origin     string   `json:"checkout_origin,omitempty"`
	Recipients []string `json:"recipients,omitempty"`
}

func (p ChannelOptions) valid(project bool, chat string) bool {
	if p.Topic != "" {
		n, e := strconv.ParseInt(p.Topic, 10, 32)
		if e != nil || n <= 0 || strconv.FormatInt(n, 10) != p.Topic {
			return false
		}
	}
	if p.Delay < 0 || p.Delay > 1440 || !oneOf(p.Locale, "", "ru", "en", "zh") || len(p.Recipients) > 8 || !project && (p.Links) {
		return false
	}
	seen := map[string]bool{chat: true}
	for _, id := range p.Recipients {
		if !chatPattern.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}
func botLink(ctx context.Context, db *sql.DB, p workspacePrefs, scope string, accessRev, item int64, amount, method string) string {
	if directRails[method] == "" || !strings.HasPrefix(p.Origin, "https://") {
		return ""
	}
	a, b, _ := strings.Cut(amount, ".")
	if len(b) > 2 {
		return ""
	}
	amount = a + "." + (b + "00")[:2]
	if !directUSD.MatchString(amount) || amount == "0.00" {
		return ""
	}
	key := sha256.Sum256([]byte(fmt.Sprintf("telegram/link/v1/%s/%d/%d", scope, p.Revision, item)))
	id, err := randomID("", 32)
	if err != nil {
		return ""
	}
	// Lock the same revision that authorized the private user, and pin terms.
	err = db.QueryRowContext(ctx, `WITH permission AS (
 SELECT scope FROM huetix_coss.preferences WHERE scope=$1 AND section='telegram' AND revision=$2 AND sealed IS NOT NULL FOR SHARE),
 staff AS (SELECT scope FROM huetix_coss.preferences WHERE scope=$1 AND section='command-access-v1' AND revision=$7 FOR SHARE)
 INSERT INTO huetix_m0.paylinks(id,project_id,owner_username,request_id,methods,fixed_amount)
 SELECT $3,p.id,p.owner_username,$4,$5,$6 FROM permission JOIN huetix_m0.projects p ON p.id=scope WHERE $7::bigint=0 OR EXISTS(SELECT FROM staff)
 ON CONFLICT DO NOTHING RETURNING id`, scope, p.Revision, id, hex.EncodeToString(key[:16]), method, amount, accessRev).Scan(&id)
	if err != nil {
		return ""
	}
	return p.Origin + "/pay/link/" + id
}

const DutySchema = `
CREATE TABLE huetix_coss.duty (
 revision bigint NOT NULL,network text NOT NULL,state text NOT NULL,since timestamptz NOT NULL DEFAULT clock_timestamp(),
 baseline boolean NOT NULL DEFAULT false, sent timestamptz, PRIMARY KEY(revision,network));
GRANT SELECT,INSERT,UPDATE ON huetix_coss.duty TO huetix_runtime;
`

func (s *Service) incidentHistory(ctx context.Context, rev int64) []gin.H {
	list := []gin.H{}
	rows, e := s.db.QueryContext(ctx, `SELECT network,state,since,sent FROM huetix_coss.duty WHERE revision=$1 ORDER BY network`, rev)
	if e != nil {
		return list
	}
	defer rows.Close()
	for rows.Next() {
		var name, state string
		var since time.Time
		var sent *time.Time
		if rows.Scan(&name, &state, &since, &sent) == nil {
			list = append(list, gin.H{"network": name, "state": state, "since": since, "sent": sent})
		}
	}
	return list
}
func RunDutyAlerts(ctx context.Context, db *sql.DB, key []byte, check func(context.Context, string) (string, error)) {
	box, e := botCipher(key)
	if e != nil {
		return
	}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		checkDutyAlerts(ctx, db, box, workspaceBot, check)
	}
}

func checkDutyAlerts(ctx context.Context, db *sql.DB, box cipher.AEAD, client *http.Client, check func(context.Context, string) (string, error)) {
	p, secret, e := readPrefs(ctx, db, "", "alerts")
	if e != nil || !p.Enabled || p.Paused || !(p.Down || p.Partial || p.Restored) || len(secret) < box.Overhead() {
		return
	}
	token, e := box.Open(nil, nil, secret, []byte(":"+p.Chat))
	if e != nil {
		return
	}
	for _, name := range []string{"bsc", "ton", "tron", "ethereum", "bitcoin", "litecoin"} {
		state := ""
		if name == "bitcoin" || name == "litecoin" {
			if db.QueryRowContext(ctx, `SELECT CASE WHEN incident THEN 'unavailable' WHEN checked_at BETWEEN clock_timestamp()-interval '145 seconds' AND clock_timestamp() THEN 'ready' ELSE 'partial' END FROM huetix_utxo.cursor WHERE network=$1`, name+":main").Scan(&state) != nil {
				continue
			}
		} else {
			v, err := check(ctx, name)
			if err != nil || v == "missing" {
				continue
			}
			state = v
		}
		if !oneOf(state, "ready", "unavailable", "partial") {
			continue
		}
		var since time.Time
		var sent *time.Time
		var baseline, due bool
		// In a ready row, baseline suppresses recovery. In a degraded row,
		// it records a stage observed at or beyond the delay, and carries
		// that evidence across degraded stages. Recovery alone cannot
		// confirm the duration of a previously observed degraded stage.
		err := db.QueryRowContext(ctx, `INSERT INTO huetix_coss.duty AS d(revision,network,state,since,baseline)
 VALUES($1,$2,$3,statement_timestamp(),$3='ready' OR $4::integer=0)
 ON CONFLICT(revision,network) DO UPDATE SET state=excluded.state,
 since=CASE WHEN d.state=excluded.state THEN d.since ELSE excluded.since END,
 baseline=CASE
  WHEN d.state=excluded.state THEN d.baseline OR (
   d.state<>'ready' AND d.since <= excluded.since - $4::integer * interval '1 minute')
  WHEN d.state='ready' THEN excluded.baseline
  WHEN excluded.state='ready' THEN NOT (d.baseline OR d.sent IS NOT NULL)
  ELSE d.baseline OR d.sent IS NOT NULL OR excluded.baseline
 END,
 sent=CASE WHEN d.state=excluded.state THEN d.sent END
 RETURNING since,sent,baseline,since <= statement_timestamp() - $4::integer * interval '1 minute'`, p.Revision, name, state, p.Delay).Scan(&since, &sent, &baseline, &due)
		if err != nil || sent != nil {
			continue
		}
		switch state {
		case "ready":
			if baseline || !p.Restored {
				continue
			}
		case "unavailable":
			if !due || !p.Down {
				continue
			}
		case "partial":
			if !due || !p.Partial {
				continue
			}
		}
		if !deliverDutyAlert(ctx, db, client, p, string(token), name, state, since) {
			break
		}
	}
}

func deliverDutyAlert(parent context.Context, db *sql.DB, client *http.Client, p workspacePrefs, token, name, state string, since time.Time) bool {
	ctx, cancel := context.WithTimeout(parent, 7*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false
	}
	defer tx.Rollback()
	// Serialize the send against replacement or disconnection of this
	// revision. The observation upsert already committed before this lock.
	var revision int64
	if tx.QueryRowContext(ctx, `SELECT revision FROM huetix_coss.preferences
 WHERE scope='' AND section='alerts' AND revision=$1 AND sealed IS NOT NULL FOR SHARE`, p.Revision).Scan(&revision) != nil {
		return false
	}
	label := map[string]string{"ready": "Работа восстановлена", "unavailable": "Недоступен", "partial": "Частично доступен"}[state]
	if p.Locale == "en" {
		label = map[string]string{"ready": "Service restored", "unavailable": "Unavailable", "partial": "Partially available"}[state]
	}
	if p.Locale == "zh" {
		label = map[string]string{"ready": "已恢复", "unavailable": "不可用", "partial": "部分可用"}[state]
	}
	if sendTopic(ctx, client, token, p.Chat, p.Topic, "Huetix · "+strings.ToUpper(name)+" · "+label) {
		if _, err := tx.ExecContext(ctx, `UPDATE huetix_coss.duty SET sent=now() WHERE revision=$1 AND network=$2 AND state=$3 AND since=$4`, p.Revision, name, state, since); err == nil {
			_ = tx.Commit()
		}
	}
	return true
}
