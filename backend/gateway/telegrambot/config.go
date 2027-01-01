package telegrambot

import (
	"context"
	"crypto/hmac"
	"database/sql"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/telegramdelivery"
)

// Preview is bound to the exact bot, target mode, owner, installation,
// currently saved revision and short-lived confirmation. No token is echoed.
type Request struct {
	Revision string `json:"revision"`
	Mode     string `json:"mode"`
	Token    string `json:"token"`
	Approval string `json:"approval"`
}
type Preview struct {
	Username string `json:"username"`
	Mode     string `json:"mode"`
	Inline   bool   `json:"inline"`
	Change   string `json:"change"`
	Approval string `json:"approval"`
}

func (r *Runtime) proof(in Request, c config, expiry string) string {
	payload := strings.Join([]string{r.owner, r.origin, in.Revision, in.Mode, c.token, c.name, expiry}, "\x00")
	return expiry + "." + base64.RawURLEncoding.EncodeToString(mac(r.mac, payload))
}
func (r *Runtime) proposed(ctx context.Context, c config, in Request) (config, string, error) {
	if in.Revision != idText(c.rev) {
		return c, "", ErrConflict
	}
	if in.Mode != "webhook" && in.Mode != "polling" && in.Mode != "off" {
		return c, "", ErrInvalid
	}
	// An orphaned poll cannot be replaced merely on a timeout. Recovery
	// requires revoking its credential and proving that a different token
	// is live for the same bot, under the installation lock on Apply.
	if c.state == "switching" || c.flight && (c.state != "hold" || in.Token == "" || in.Token == c.token) {
		return c, "", ErrConflict
	}
	if in.Mode == "off" && (c.rev == 0 || in.Token != "") {
		return c, "", ErrInvalid
	}
	next := c
	change := "mode"
	next.mode = in.Mode
	if in.Token != "" {
		next.token = in.Token
	}
	if _, err := telegramdelivery.NewToken(next.token); err != nil {
		return c, "", ErrInvalid
	}
	id, _, _ := strings.Cut(next.token, ":")
	next.bot, _ = strconv.ParseInt(id, 10, 64)
	if next.bot != c.bot {
		if c.flight || c.mode != "off" || c.state != "off" {
			return c, "", ErrConflict
		}
		next.epoch++
		change = "replace"
		if c.bot == 0 {
			change = "connect"
		}
	} else if next.token != c.token {
		change = "rotate"
	}
	if c.token != next.token {
		next.gen++
	}
	next.rev++
	me, err := r.api.identity(ctx, next.token, next.bot)
	if err != nil {
		return c, "", err
	}
	if c.flight {
		// A different string alone is insufficient. The old credential must
		// have stopped working at Telegram as well.
		_, oldErr := r.api.identity(ctx, c.token, c.bot)
		var rejected *callError
		if !errors.As(oldErr, &rejected) || rejected.status != 401 {
			return c, "", ErrConflict
		}
	}
	next.name, next.inline = me.Name, me.Inline
	url, err := r.api.hook(ctx, next.token)
	if err != nil {
		return c, "", err
	}
	if url != "" && (next.bot != c.bot || c.path == "" || url != r.hookURL(c)) {
		return c, "", ErrForeign
	}
	if next.bot != c.bot || next.path == "" || c.mode != "webhook" && in.Mode == "webhook" && url == "" {
		next.path = random()
	}
	next.secret = random()
	return next, change, nil
}
func (r *Runtime) Preview(ctx context.Context, in Request) (Preview, error) {
	c, err := r.read(ctx, r.db)
	if err != nil {
		return Preview{}, err
	}
	if in.Approval != "" {
		return Preview{}, ErrInvalid
	}
	// A normal poll may be in progress. Apply always waits for the exclusive
	// receiver lock and checks the durable flight marker again.
	if c.state == "ready" {
		c.flight = false
	}
	next, change, err := r.proposed(ctx, c, in)
	if err != nil {
		return Preview{}, err
	}
	return Preview{next.name, next.mode, next.inline, change, r.proof(in, next, idText(time.Now().Unix()+180))}, nil
}

var updateKinds = []string{"message", "callback_query", "inline_query"}

func (r *Runtime) Apply(ctx context.Context, in Request, stillOwner func() bool) (Status, error) {
	var result Status
	err := r.exclusive(ctx, true, func(conn *sql.Conn, old config) error {
		if !stillOwner() {
			return ErrUnauthorized
		}
		next, _, err := r.proposed(ctx, old, in)
		if err != nil {
			return err
		}
		expiry, _, _ := strings.Cut(in.Approval, ".")
		end, err := strconv.ParseInt(expiry, 10, 64)
		if err != nil || end < time.Now().Unix() || !hmac.Equal([]byte(in.Approval), []byte(r.proof(in, next, expiry))) {
			return ErrApproval
		}
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return ErrUnavailable
		}
		defer tx.Rollback()
		// Webhook admission holds a share lock while accepting into the inbox.
		var rev int64
		if tx.QueryRowContext(ctx, "SELECT revision FROM huetix_telegram_bot.receiver WHERE singleton FOR UPDATE").Scan(&rev) != nil || rev != old.rev {
			return ErrConflict
		}
		var pending bool
		if tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM huetix_telegram_bot.inbox WHERE payload IS NOT NULL)").Scan(&pending) != nil {
			return ErrUnavailable
		}
		if pending && next.bot != old.bot {
			return ErrConflict
		}
		blob := r.aead.Seal(nil, nil, []byte(next.token+"\n"+next.secret), r.aad("credential", next, next.rev))
		err = affected(tx.ExecContext(ctx, `UPDATE huetix_telegram_bot.receiver SET
   revision=$1,bot_id=$2,epoch=$3,generation=$4,username=$5,inline_enabled=$6,credential=$7,mode=$8,
   state='switching',in_flight=false,hook_path=$9,updated_at=clock_timestamp(),last_poll=NULL,resume_at=NULL,menu_installed=false,
   last_received=CASE WHEN bot_id=$2 THEN last_received END,
   last_delivery=CASE WHEN bot_id=$2 THEN last_delivery ELSE 'none' END
   WHERE singleton AND revision=$10 AND owner_username=$11 AND in_flight=$12`,
			next.rev, next.bot, next.epoch, next.gen, next.name, next.inline, blob, next.mode, next.path, old.rev, r.owner, old.flight))
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_telegram_bot.change_log(revision,owner_username,bot_id,generation,mode) VALUES($1,$2,$3,$4,$5)`, next.rev, r.owner, next.bot, next.gen, next.mode); err != nil {
			return ErrUnavailable
		}
		if !stillOwner() {
			return ErrUnauthorized
		}
		if err = tx.Commit(); err != nil {
			return ErrUnavailable
		}
		// The durable intermediate state fences every receiver until registration
		// is positively confirmed. No network I/O in the database transaction.
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 14*time.Second)
		defer cancel()
		err = r.register(work, next)
		state := "ready"
		if next.mode == "off" {
			state = "off"
		}
		if err != nil {
			state = stateFor(err)
		}
		menu := state == "ready" && r.api.commands(work, next.token) == nil
		finish, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		if e := affected(conn.ExecContext(finish, `UPDATE huetix_telegram_bot.receiver SET state=$1, menu_installed=$2 WHERE singleton AND revision=$3 AND state='switching'`, state, menu, next.rev)); e != nil {
			return e
		}
		saved, e := r.read(finish, conn)
		if e != nil {
			return e
		}
		result = saved.status()
		return nil
	})
	return result, err
}

func (r *Runtime) register(ctx context.Context, c config) error {
	actual, err := r.api.hook(ctx, c.token)
	if err != nil {
		return err
	}
	if actual != "" && actual != r.hookURL(c) {
		return ErrForeign
	}
	expected := ""
	if c.mode == "webhook" {
		expected = r.hookURL(c)
		err = r.api.yes(ctx, c.token, "setWebhook", map[string]any{"url": expected, "secret_token": c.secret, "drop_pending_updates": false, "allowed_updates": updateKinds, "max_connections": 1})
	} else if actual != "" {
		err = r.api.yes(ctx, c.token, "deleteWebhook", map[string]any{"drop_pending_updates": false})
	}
	if err != nil {
		return err
	}
	got, err := r.api.hook(ctx, c.token)
	if err != nil || got != expected {
		return ErrUnavailable
	}
	return nil
}

func UserError(err error) string {
	var e *callError
	switch {
	case errors.Is(err, ErrForeign):
		return "foreign_webhook"
	case errors.Is(err, ErrConflict):
		return "bot_conflict"
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrApproval):
		return "invalid_bot"
	case errors.As(err, &e) && (e.status == 401 || e.status == 404):
		return "invalid_bot"
	default:
		return "bot_unavailable"
	}
}
