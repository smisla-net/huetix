package telegrambot

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/telegrammanage/dialog"
)

// A cursor is a hint only for this particular uninterrupted polling loop.
// Restart, rotation, mode changes and prolonged silence always omit offset.
type cursor struct {
	revision, next int64
	observed       time.Time
}

func (c *cursor) request(revision int64, now time.Time) map[string]any {
	args := map[string]any{"timeout": 2, "limit": 12, "allowed_updates": updateKinds}
	if revision == c.revision && c.next > 0 && !now.Before(c.observed) && now.Sub(c.observed) < 7*24*time.Hour {
		args["offset"] = c.next
	}
	// A hint is single-use. A successful empty poll must not
	// carry a stale high offset across Telegram's ID reset.
	c.next = 0
	return args
}

type updateHead struct {
	ID      *int64 `json:"update_id"`
	Message *struct {
		Chat struct {
			Type string `json:"type"`
		} `json:"chat"`
	} `json:"message"`
}

func (r *Runtime) accept(ctx context.Context, c config, raw []byte) (int64, error) {
	var u updateHead
	if len(raw) > maxUpdate || !uniqueJSON(raw) || json.Unmarshal(raw, &u) != nil || u.ID == nil || *u.ID < 0 || *u.ID >= 1<<52 {
		return 0, ErrInvalid
	}
	id := *u.ID
	// Group discussions are never support replies or staff commands.
	// Ignore them before recording any payload, including legacy /reply.
	if u.Message != nil && u.Message.Chat.Type != "private" {
		return id, nil
	}
	minimal, ok := dialog.MinimalUpdate(raw, c.bot)
	if !ok {
		return id, nil
	}
	sealed := r.aead.Seal(nil, nil, minimal, r.aad("inbox", c, id))
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, ErrUnavailable
	}
	defer tx.Rollback()
	var admitted bool
	err = tx.QueryRowContext(ctx, `SELECT true FROM huetix_telegram_bot.receiver WHERE singleton AND revision=$1 AND state='ready' AND owner_username=$2 FOR UPDATE`, c.rev, r.owner).Scan(&admitted)
	if err != nil || !admitted {
		return 0, ErrUnavailable
	}
	var count int
	if tx.QueryRowContext(ctx, "SELECT count(*) FROM huetix_telegram_bot.inbox WHERE payload IS NOT NULL").Scan(&count) != nil || count >= 4096 {
		return 0, ErrUnavailable
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO huetix_telegram_bot.inbox(bot_id,epoch,update_id,payload) VALUES($1,$2,$3,$4) ON CONFLICT(bot_id,update_id) DO NOTHING`, c.bot, c.epoch, id, sealed)
	if err != nil {
		return 0, ErrUnavailable
	}
	if n, _ := result.RowsAffected(); n == 1 {
		if _, err = tx.ExecContext(ctx, `UPDATE huetix_telegram_bot.receiver SET last_received=clock_timestamp() WHERE singleton`); err != nil {
			return 0, ErrUnavailable
		}
	}
	if tx.Commit() != nil {
		return 0, ErrUnavailable
	}
	return id, nil
}

// Mount only behind stock TLS/trusted-proxy admission on the owner domain.
func (r *Runtime) Webhook(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	secrets := req.Header.Values("X-Telegram-Bot-Api-Secret-Token")
	media, _, _ := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if req.Method != "POST" || "https://"+req.Host != r.origin || req.URL.ForceQuery || req.URL.RawQuery != "" || len(secrets) != 1 || len(secrets[0]) != 32 || !strings.HasPrefix(req.URL.EscapedPath(), WebhookPrefix) || media != "application/json" || len(req.Header.Values("Content-Type")) != 1 || req.ContentLength > maxUpdate {
		w.WriteHeader(404)
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), 6*time.Second)
	defer cancel()
	cfg, err := r.read(ctx, r.db)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	if cfg.mode != "webhook" || cfg.state != "ready" || req.URL.EscapedPath() != WebhookPrefix+cfg.path || subtle.ConstantTimeCompare([]byte(secrets[0]), []byte(cfg.secret)) != 1 {
		w.WriteHeader(404)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, req.Body, maxUpdate))
	if err != nil {
		w.WriteHeader(400)
		return
	}
	// Serialize admission with cutovers. Refuse a stale sender even
	// if its body arrived while the webhook was being switched off.
	err = r.exclusive(ctx, true, func(_ *sql.Conn, c config) error {
		if c.rev != cfg.rev || c.state != "ready" {
			return ErrConflict
		}
		_, err := r.accept(ctx, c, raw)
		return err
	})
	if err != nil {
		w.WriteHeader(503)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (r *Runtime) poll(ctx context.Context, conn *sql.Conn, c config, position *cursor) error {
	if c.resume.Valid && c.resume.Time.After(time.Now()) {
		return nil
	}
	if position.revision != c.rev {
		// Never implicitly commandeer an existing webhook after process restart.
		url, err := r.api.hook(ctx, c.token)
		if err != nil {
			return err
		}
		if url != "" {
			_, _ = conn.ExecContext(ctx, `UPDATE huetix_telegram_bot.receiver SET state='conflict' WHERE singleton AND revision=$1`, c.rev)
			return ErrConflict
		}
	}
	if err := affected(conn.ExecContext(ctx, `UPDATE huetix_telegram_bot.receiver SET in_flight=true WHERE singleton AND revision=$1 AND NOT in_flight AND state='ready'`, c.rev)); err != nil {
		return err
	}
	var batch []json.RawMessage
	// Let a started short poll finish on orderly shutdown. Its result
	// cannot advance the offset if the parent no longer accepts work.
	pollCtx, cancelPoll := context.WithTimeout(context.WithoutCancel(ctx), 9*time.Second)
	callErr := r.api.call(pollCtx, c.token, "getUpdates", position.request(c.rev, time.Now()), &batch)
	cancelPoll()
	finish, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	// A canceled/unconfirmed network call cannot advance a local hint. A
	// persisted flight marker (process loss) requires explicit operator review.
	var apiErr *callError
	state, delay := "ready", 0
	if callErr != nil {
		delay = 5
		*position = cursor{}
		if !errors.As(callErr, &apiErr) || apiErr.status < 400 || apiErr.status >= 500 {
			// No authenticated terminal response. Keep the marker until
			// the previous credential is independently retired.
			return affected(conn.ExecContext(finish, `UPDATE huetix_telegram_bot.receiver SET state='hold' WHERE singleton AND revision=$1 AND in_flight`, c.rev))
		} else {
			delay = max(delay, min(apiErr.retry, 86400))
			if apiErr.status == 409 || apiErr.status == 401 || apiErr.status == 429 && (apiErr.retry < 1 || apiErr.retry > 86400) {
				state = stateFor(callErr)
			}
		}
	}
	if err := affected(conn.ExecContext(finish, `UPDATE huetix_telegram_bot.receiver SET in_flight=false,state=$2,resume_at=CASE WHEN $3::int>0 THEN clock_timestamp()+$3::int*interval '1 second' END WHERE singleton AND revision=$1 AND in_flight`, c.rev, state, delay)); err != nil {
		return err
	}
	if callErr != nil {
		return callErr
	}
	if len(batch) > 12 {
		return ErrUnavailable
	}
	position.revision = c.rev
	var latest int64 = -1
	for _, raw := range batch {
		id, err := r.accept(ctx, c, raw)
		if err != nil {
			return err
		}
		if id <= latest {
			return ErrInvalid
		}
		latest = id
	}
	if err := affected(conn.ExecContext(ctx, `UPDATE huetix_telegram_bot.receiver SET last_poll=clock_timestamp() WHERE singleton AND revision=$1 AND state='ready'`, c.rev)); err != nil {
		return err
	}
	if latest >= 0 {
		position.next = latest + 1
		position.observed = time.Now()
	}
	return nil
}

func (r *Runtime) dispatch(ctx context.Context, conn *sql.Conn, c config) (done bool, resultErr error) {
	if c.paused {
		return false, nil
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return false, ErrUnavailable
	}
	defer tx.Rollback()
	var id int64
	var blob []byte
	err = tx.QueryRowContext(ctx, `SELECT update_id,payload FROM huetix_telegram_bot.inbox WHERE bot_id=$1 AND epoch=$2 AND payload IS NOT NULL ORDER BY seq LIMIT 1 FOR UPDATE`, c.bot, c.epoch).Scan(&id, &blob)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, ErrUnavailable
	}
	finish, acquired, err := r.deliveryGate.TryAcquire(ctx, c.bot)
	if err != nil {
		return false, ErrUnavailable
	}
	if !acquired {
		return false, nil
	}
	var attemptedSend bool
	var sendErr error
	release := func() error {
		if finish == nil {
			return nil
		}
		complete := finish
		finish = nil
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return complete(cleanup, attemptedSend, sendErr)
	}
	defer func() {
		if release() != nil {
			resultErr = ErrUnavailable
		}
	}()
	raw, err := r.aead.Open(nil, nil, blob, r.aad("inbox", c, id))
	if err != nil {
		return false, ErrUnavailable
	}
	defer clear(raw)
	d := &directory{runtime: r, cfg: c}
	calls, err := dialog.Respond(ctx, tx, d, c.bot, c.epoch, raw)
	if err != nil {
		return false, err
	}
	err = affected(tx.ExecContext(ctx, `UPDATE huetix_telegram_bot.inbox SET payload=NULL,completed_at=clock_timestamp() WHERE bot_id=$1 AND update_id=$2 AND payload IS NOT NULL`, c.bot, id))
	if err != nil {
		return false, err
	}
	if len(calls) > 0 {
		// Completion is not delivery. Mark unknown before sending, never replay
		// a possibly delivered private link following a connection loss.
		if err = affected(tx.ExecContext(ctx, `UPDATE huetix_telegram_bot.receiver SET last_delivery='unknown' WHERE singleton AND revision=$1 AND state='ready'`, c.rev)); err != nil {
			return false, err
		}
	}
	if tx.Commit() != nil {
		return false, ErrUnavailable
	}
	if len(calls) == 0 {
		return true, nil
	}
	// Deliver the requested private screen first. A stale callback ACK must
	// not turn a confirmed screen into a failure or consume its rate slot.
	if len(calls) == 2 && calls[0].Method == "answerCallbackQuery" {
		calls[0], calls[1] = calls[1], calls[0]
	}
	receipt := "unknown"
	for _, call := range calls {
		// Never erase the user's selection until Telegram has confirmed
		// its private replacement. A lost response is not confirmation.
		if call.Method == "deleteMessage" && receipt != "accepted" {
			continue
		}
		if (call.Method == "sendMessage" || call.Method == "sendRichMessage" || call.Method == "editMessageText" || call.Method == "answerInlineQuery") && !d.current(ctx) {
			receipt = "rejected"
			continue
		}
		var res json.RawMessage
		attempted := "accepted"
		attemptedSend = true
		err = r.api.call(ctx, c.token, call.Method, call.Payload, &res)
		// Retry as plain HTML only on an explicit format/method rejection.
		// Ambiguous delivery (including network errors) must never be replayed.
		var rejected *callError
		if call.Fallback != nil && errors.As(err, &rejected) && (rejected.status == 400 || rejected.status == 404) && d.current(ctx) {
			call = *call.Fallback
			res = nil
			err = r.api.call(ctx, c.token, call.Method, call.Payload, &res)
		}
		sendErr = err
		if err != nil {
			var e *callError
			attempted = "unknown"
			if errors.As(err, &e) && e.status >= 400 && e.status < 500 {
				attempted = "rejected"
				if e.status == 429 {
					if !auxiliary(call) || len(calls) == 1 {
						receipt = attempted
					}
					if release() != nil {
						return true, ErrUnavailable
					}
					break
				}
			}
		} else if !acceptedReply(call, res) {
			attempted = "unknown"
		}
		if !auxiliary(call) || len(calls) == 1 {
			receipt = attempted
		}
	}
	return true, affected(conn.ExecContext(ctx, `UPDATE huetix_telegram_bot.receiver SET last_delivery=$1 WHERE singleton AND revision=$2`, receipt, c.rev))
}
func auxiliary(c dialog.Call) bool {
	return c.Method == "answerCallbackQuery" || c.Method == "deleteMessage"
}

func acceptedReply(call dialog.Call, raw []byte) bool {
	switch call.Method {
	case "answerCallbackQuery", "answerInlineQuery", "deleteMessage":
		return string(raw) == "true"
	case "sendMessage", "sendRichMessage", "editMessageText":
		var request struct {
			Chat    int64 `json:"chat_id"`
			Message int64 `json:"message_id"`
		}
		var reply struct {
			ID   int64 `json:"message_id"`
			Chat struct {
				ID   int64  `json:"id"`
				Type string `json:"type"`
			} `json:"chat"`
		}
		return json.Unmarshal(call.Payload, &request) == nil && json.Unmarshal(raw, &reply) == nil && reply.ID > 0 && request.Chat > 0 && request.Chat == reply.Chat.ID && reply.Chat.Type == "private" && (call.Method != "editMessageText" || request.Message == reply.ID)
	}
	return false
}
func (r *Runtime) Run(ctx context.Context) {
	if r.orders == nil {
		return
	}
	var position cursor
	var cleanup time.Time
	for ctx.Err() == nil {
		delay := time.Second
		op, stop := context.WithTimeout(ctx, 18*time.Second)
		err := r.exclusive(op, false, func(conn *sql.Conn, c config) error {
			if c.flight && c.state != "hold" || c.state == "switching" {
				// The session holding the advisory lock has ended before confirming
				// its final request. Do not take over by time alone.
				return affected(conn.ExecContext(op, `UPDATE huetix_telegram_bot.receiver SET state='hold' WHERE singleton AND revision=$1`, c.rev))
			}
			if c.state != "ready" || c.mode == "off" {
				position = cursor{}
				delay = 3 * time.Second
				return nil
			}

			if time.Now().After(cleanup) {
				_, _ = conn.ExecContext(op, `DELETE FROM huetix_telegram_bot.inbox WHERE seq IN (SELECT seq FROM huetix_telegram_bot.inbox WHERE completed_at<clock_timestamp()-interval '30 days' LIMIT 500)`)
				_, _ = conn.ExecContext(op, `DELETE FROM huetix_telegram_bot.dialog_button WHERE expires_at<=clock_timestamp()`)
				cleanup = time.Now().Add(15 * time.Minute)
			}
			done, err := r.dispatch(op, conn, c)
			if err != nil {
				return err
			}
			if done {
				delay = 60 * time.Millisecond
				return nil
			}
			if c.mode == "polling" {
				if c.resume.Valid && time.Now().Before(c.resume.Time) {
					return nil
				}
				delay = 120 * time.Millisecond
				return r.poll(op, conn, c, &position)
			}
			delay = 400 * time.Millisecond
			return nil
		})
		stop()
		if err != nil {
			delay = 2 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
