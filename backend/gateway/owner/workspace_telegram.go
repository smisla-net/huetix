package owner

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
)

var botKeyPattern = regexp.MustCompile(`^[1-9][0-9]{4,15}:[A-Za-z0-9_-]{30,100}$`)
var chatPattern = regexp.MustCompile(`^-?[1-9][0-9]{0,18}$`)

func botCipher(key []byte) (cipher.AEAD, error) {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("Huetix notifications v1"))
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}
func sendBot(ctx context.Context, client *http.Client, token, chat, message string) bool {
	return sendTopic(ctx, client, token, chat, "", message)
}
func sendTopic(ctx context.Context, client *http.Client, token, chat, topic, message string) bool {
	if !botKeyPattern.MatchString(token) || !chatPattern.MatchString(chat) {
		return false
	}
	payload := gin.H{"chat_id": chat, "text": message}
	if topic != "" {
		id, err := strconv.Atoi(topic)
		if err != nil || id <= 0 {
			return false
		}
		payload["message_thread_id"] = id
	}
	data, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.telegram.org/bot"+token+"/sendMessage", bytes.NewReader(data))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	var result struct {
		OK bool `json:"ok"`
	}
	return res.StatusCode == 200 && json.NewDecoder(io.LimitReader(res.Body, 32768)).Decode(&result) == nil && result.OK
}

var workspaceBot = &http.Client{Timeout: 6 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func notificationChannelTestText(locale string) string {
	switch locale {
	case "en":
		return "Huetix · Notification channel test"
	case "zh":
		return "Huetix · 通知频道测试"
	default:
		return "Huetix · Проверка канала уведомлений"
	}
}

func (s *Service) configureChannel(c *gin.Context, scope string, req, p workspacePrefs, next *workspacePrefs, secret *[]byte) bool {
	if !req.Enabled {
		*secret = nil
		return true
	}
	if (req.Links && s.config.InvoiceOnlyCheckout) || !req.ChannelOptions.valid(scope != "", req.Chat) || !chatPattern.MatchString(req.Chat) || (!req.Created && !req.Paid && !req.Commands && !req.Down && !req.Partial && !req.Restored) || req.Commands && (scope == "" || req.Chat[0] == '-') {
		invalid(c)
		return false
	}
	box, err := botCipher(s.config.Sources.Key)
	if err != nil {
		unavailable(c)
		return false
	}
	aad := []byte(scope + ":" + req.Chat)
	token := req.Token
	if token == "" && req.Chat == p.Chat && len(*secret) >= box.Overhead() {
		plain, e := box.Open(nil, nil, *secret, aad)
		if e != nil {
			unavailable(c)
			return false
		}
		token = string(plain)
	}
	if !botKeyPattern.MatchString(token) {
		invalid(c)
		return false
	}
	next.ChannelOptions = req.ChannelOptions
	next.Origin = s.config.CheckoutOrigin
	if !req.Paused {
		for _, id := range append([]string{req.Chat}, req.Recipients...) {
			topic := ""
			if id == req.Chat {
				topic = req.Topic
			}
			if !sendTopic(c.Request.Context(), workspaceBot, token, id, topic, notificationChannelTestText(req.Locale)) {
				unavailable(c)
				return false
			}
		}
	}
	*secret = box.Seal(nil, nil, []byte(token), aad)
	next.Chat = req.Chat
	next.Enabled = true
	next.Commands = req.Commands
	next.Created = req.Created
	next.Paid = req.Paid
	return true
}

// The notification channel is independent of merchant delivery. Bind each
// event to the enabled revision, never replay old invoices to a new chat.
const queueBotEvents = `WITH invoices AS (
 SELECT project_id,trade_id,created_at,status='paid' paid FROM huetix_m0.orders
 UNION ALL SELECT i.project_id,i.trade_id,i.created_at,b.trade_id IS NOT NULL FROM huetix_utxo.invoices i
 LEFT JOIN huetix_utxo.callback_outbox b ON b.trade_id=i.trade_id
)
INSERT INTO huetix_coss.telegram_queue(scope,revision,trade,event,target)
 SELECT p.scope,p.revision,i.trade_id,v.kind,d.target FROM huetix_coss.preferences p
 JOIN invoices i ON (p.scope='' OR p.scope=i.project_id) AND i.created_at>=p.changed_at
 CROSS JOIN (VALUES ('created'),('paid')) v(kind)
 CROSS JOIN LATERAL jsonb_array_elements_text(jsonb_build_array(p.settings->>'chat')||coalesce(p.settings->'recipients','[]'::jsonb)) d(target)
 WHERE p.section IN ('alerts','telegram') AND p.sealed IS NOT NULL AND (p.settings->>v.kind)='true' AND coalesce(p.settings->>'paused','false')='false'
 AND (v.kind='created' OR i.paid)
 AND NOT EXISTS(SELECT FROM huetix_coss.telegram_queue q WHERE
 (q.scope,q.revision,q.trade,q.event,q.target)=(p.scope,p.revision,i.trade_id,v.kind,d.target))
 LIMIT 200 ON CONFLICT DO NOTHING`

func RunNotifications(ctx context.Context, db *sql.DB, key []byte) {
	box, err := botCipher(key)
	if err != nil {
		return
	}
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		deliverNotificationBatch(ctx, db, box, workspaceBot)
	}
}

func deliverNotificationBatch(ctx context.Context, db *sql.DB, box cipher.AEAD, client *http.Client) {
	if _, err := db.ExecContext(ctx, queueBotEvents); err != nil {
		return
	}
	for i := 0; i < 20; i++ {
		var scope, trade, event, chat, target string
		var rev int64
		var sealed []byte
		err := db.QueryRowContext(ctx, `WITH candidate AS (
 SELECT q.scope,q.revision,q.trade,q.event,q.target,p.sealed,p.settings->>'chat' chat
 FROM huetix_coss.telegram_queue q JOIN huetix_coss.preferences p USING(scope,revision)
 WHERE p.section IN ('alerts','telegram') AND p.sealed IS NOT NULL AND q.sent IS NULL AND q.attempts<5 AND q.due<=clock_timestamp()
 ORDER BY q.due LIMIT 1 FOR UPDATE OF q SKIP LOCKED)
 UPDATE huetix_coss.telegram_queue q SET attempts=attempts+1,due=clock_timestamp()+interval '2 minutes'
 FROM candidate c WHERE (q.scope,q.revision,q.trade,q.event,q.target)=(c.scope,c.revision,c.trade,c.event,c.target)
 RETURNING q.scope,q.revision,q.trade,q.event,q.target,c.chat,c.sealed`).Scan(&scope, &rev, &trade, &event, &target, &chat, &sealed)
		if err != nil {
			break
		}
		if len(sealed) < box.Overhead() {
			continue
		}
		token, e := box.Open(nil, nil, sealed, []byte(scope+":"+chat))
		if e != nil {
			continue
		}
		label := "Выставлен счёт"
		if event == "paid" {
			label = "Платёж подтверждён"
		}
		section := "telegram"
		if scope == "" {
			section = "alerts"
		}
		p, _, e := readPrefs(ctx, db, scope, section)
		if e != nil || p.Revision != rev || p.Paused {
			continue
		}
		if p.Locale == "en" {
			label = map[string]string{"paid": "Payment confirmed", "created": "Invoice created"}[event]
		}
		if p.Locale == "zh" {
			label = map[string]string{"paid": "付款已确认", "created": "账单已创建"}[event]
		}
		if !oneOf(target, append([]string{chat}, p.Recipients...)...) {
			continue
		}
		topic := ""
		if target == chat {
			topic = p.Topic
		}
		if sendTopic(ctx, client, string(token), target, topic, "Huetix · "+label+" · "+trade) {
			_, _ = db.ExecContext(ctx, `UPDATE huetix_coss.telegram_queue SET sent=clock_timestamp() WHERE scope=$1 AND revision=$2 AND trade=$3 AND event=$4 AND target=$5`, scope, rev, trade, event, target)
		}
	}
}
