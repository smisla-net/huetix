package telegrambot

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/telegrammanage/grantstore"
	"github.com/smisla-net/huetix/backend/gateway/telegramruntimeconfig"
)

const WebhookPrefix = "/api/telegram/hook/"

type Runtime struct {
	db            *sql.DB
	owner, origin string
	api           api
	aead          cipher.AEAD
	mac           []byte
	orders        *orderstore.Store
	deliveryGate  *DeliveryGate
}
type config struct {
	rev, bot, epoch, gen         int64
	name, mode, state, path      string
	inline, flight, menu, paused bool
	token, secret                string
	last, poll, resume           sql.NullTime
	delivery                     string
}
type Status struct {
	Revision string `json:"revision"`
	Username string `json:"username"`
	Mode     string `json:"mode"`
	State    string `json:"state"`
	Inline   bool   `json:"inline"`
	Commands bool   `json:"commands"`
	Received string `json:"received"`
	Delivery string `json:"delivery"`
}

func (c config) status() Status {
	s := Status{Revision: idText(c.rev), Username: c.name, Mode: c.mode, State: c.state, Inline: c.inline, Commands: c.menu, Delivery: c.delivery}
	if c.paused {
		s.Delivery = "paused"
	}
	if c.flight && c.state == "hold" {
		s.State = "interrupted"
	}
	if c.last.Valid {
		s.Received = c.last.Time.UTC().Format(time.RFC3339)
	}
	if s.State == "ready" && c.mode == "polling" && (!c.poll.Valid || time.Since(c.poll.Time) > 30*time.Second) {
		s.State = "waiting"
	}
	if s.State == "ready" && c.resume.Valid && c.resume.Time.After(time.Now()) {
		s.State = "backoff"
	}
	return s
}
func (r *Runtime) Matches(db *sql.DB, user, origin string) bool {
	return r != nil && r.db == db && user == r.owner && origin == r.origin
}
func (r *Runtime) Bind(orders *orderstore.Store) {
	if orders != nil && orders.DB == r.db {
		r.orders = orders
	}
}
func Open(ctx context.Context, db *sql.DB, owner, origin, path string) (*Runtime, error) {
	key, err := telegramruntimeconfig.CommandKey(path)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer clear(key)
	return open(ctx, db, owner, origin, key, newAPI())
}
func open(ctx context.Context, db *sql.DB, owner, origin string, key []byte, a api) (*Runtime, error) {
	u, err := url.Parse(origin)
	if db == nil || owner == "" || len(key) != 32 || err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" || origin != "https://"+u.Host {
		return nil, ErrInvalid
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrInvalid
	}
	seal, err := cipher.NewGCMWithRandomNonce(b)
	if err != nil {
		return nil, ErrInvalid
	}
	r := &Runtime{db: db, owner: owner, origin: origin, api: a, aead: seal, mac: mac(key, "huetix-management-v1")}
	r.deliveryGate, err = OpenDeliveryGate(ctx, db)
	if err != nil {
		return nil, ErrUnavailable
	}
	if _, err = r.read(ctx, db); err != nil {
		return nil, ErrUnavailable
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer tx.Rollback()
	if grantstore.QualifyCommandReadV1(ctx, tx) != nil {
		return nil, ErrUnavailable
	}
	var ok bool
	err = tx.QueryRowContext(ctx, `SELECT count(*)=7 AND bool_and(c.relowner=n.nspowner AND NOT c.relrowsecurity AND NOT c.relforcerowsecurity AND NOT c.relispartition AND NOT c.relhasrules AND c.relkind='r' AND c.relpersistence='p' AND has_table_privilege(current_user,c.oid,'SELECT') AND NOT has_table_privilege(current_user,c.oid,'TRUNCATE,TRIGGER,SELECT WITH GRANT OPTION') AND NOT EXISTS(SELECT 1 FROM pg_catalog.aclexplode(c.relacl) x WHERE x.grantee NOT IN (c.relowner, (SELECT oid FROM pg_catalog.pg_roles WHERE rolname=current_user)))) FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON c.relnamespace=n.oid WHERE n.nspname='huetix_telegram_bot' AND c.relname IN ('receiver','inbox','change_log','dialog_session','dialog_button','dialog_last_link','send_pause') AND NOT has_schema_privilege(current_user,n.oid,'CREATE')`).Scan(&ok)
	if err != nil || !ok {
		return nil, ErrUnavailable
	}
	return r, nil
}
func mac(key []byte, text string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(text))
	return h.Sum(nil)
}
func random() string {
	var v [24]byte
	rand.Read(v[:])
	return base64.RawURLEncoding.EncodeToString(v[:])
}
func (r *Runtime) aad(domain string, c config, n int64) []byte {
	return []byte(strings.Join([]string{"huetix-bot-v1", domain, r.owner, r.origin, idText(c.bot), idText(c.epoch), idText(n)}, "\x00"))
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

var username = regexp.MustCompile("^[A-Za-z0-9_]{3,64}$")

func (r *Runtime) read(ctx context.Context, q queryer) (config, error) {
	var c config
	var sealed []byte
	err := q.QueryRowContext(ctx, `SELECT revision,bot_id,epoch,generation,username,mode,state,hook_path,inline_enabled,in_flight,credential,last_received,last_poll,resume_at,last_delivery,menu_installed,
        EXISTS(SELECT 1 FROM huetix_telegram_bot.send_pause h WHERE h.bot_id=receiver.bot_id AND (h.resume_at IS NULL OR h.resume_at>clock_timestamp()))
        FROM huetix_telegram_bot.receiver WHERE singleton AND owner_username=$1`, r.owner).Scan(&c.rev, &c.bot, &c.epoch, &c.gen, &c.name, &c.mode, &c.state, &c.path, &c.inline, &c.flight, &sealed, &c.last, &c.poll, &c.resume, &c.delivery, &c.menu, &c.paused)
	if err != nil {
		return config{}, ErrUnavailable
	}
	if c.rev != 0 {
		raw, err := r.aead.Open(nil, nil, sealed, r.aad("credential", c, c.rev))
		if err != nil {
			return config{}, ErrUnavailable
		}
		defer clear(raw)
		var ok bool
		c.token, c.secret, ok = strings.Cut(string(raw), "\n")
		if !ok || len(c.secret) != 32 || len(c.path) != 32 || !username.MatchString(c.name) || !strings.HasPrefix(c.token, idText(c.bot)+":") {
			return config{}, ErrUnavailable
		}
	}
	return c, nil
}
func (r *Runtime) Status(ctx context.Context) (Status, error) {
	c, err := r.read(ctx, r.db)
	if err != nil {
		return Status{}, err
	}
	return c.status(), nil
}
func (r *Runtime) Receiver(ctx context.Context) (int64, int64, bool, error) {
	c, err := r.read(ctx, r.db)
	return c.bot, c.gen, c.status().State == "ready" && c.mode != "off", err
}
func (r *Runtime) hookURL(c config) string { return r.origin + WebhookPrefix + c.path }

// A session lock serializes a poll, command dispatch or mode change across
// replicas, without holding a write transaction during Telegram I/O. Never
// return a connection to the pool if its lock release cannot be confirmed.
func (r *Runtime) exclusive(ctx context.Context, wait bool, f func(*sql.Conn, config) error) error {
	conn, err := r.db.Conn(ctx)
	if err != nil {
		return ErrUnavailable
	}
	defer conn.Close()
	var locked, declined bool
	defer func() {
		if declined {
			return
		}
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		var released bool
		if !locked || conn.QueryRowContext(cleanup, "SELECT pg_catalog.pg_advisory_unlock(1481196617, 23421)").Scan(&released) != nil || !released {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	if wait {
		_, err = conn.ExecContext(ctx, "SELECT pg_catalog.pg_advisory_lock(1481196617, 23421)")
		locked = err == nil
	} else {
		err = conn.QueryRowContext(ctx, "SELECT pg_catalog.pg_try_advisory_lock(1481196617, 23421)").Scan(&locked)
		if err == nil && !locked {
			declined = true
			return ErrConflict
		}
	}
	if !locked || err != nil {
		return ErrUnavailable
	}
	c, err := r.read(ctx, conn)
	if err != nil {
		return err
	}
	return f(conn, c)
}
func affected(res sql.Result, err error) error {
	if err != nil {
		return ErrUnavailable
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return ErrConflict
	}
	return nil
}
func stateFor(err error) string {
	var e *callError
	if errors.As(err, &e) && e.status == 409 {
		return "conflict"
	}
	return "hold"
}
