package telegramdelivery

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"time"
)

// BotSendGate selects the existing project-delivery bot gate when that
// optional store is installed. Command-only installations may keep their own
// backoff. Stop command sending before provisioning the project-delivery store
// and restart it afterwards to select the shared gate. Existing project
// notification jobs and tests continue to use their original gate and ACL.
type BotSendGate struct {
	db     *sql.DB
	shared bool
}

type BotSendReservation struct {
	db    *sql.DB
	nonce string
}

const botGateModeSQL = `
WITH n AS MATERIALIZED (
    SELECT oid, nspowner FROM pg_catalog.pg_namespace WHERE nspname='huetix_notify'
), gate AS MATERIALIZED (
    SELECT c.oid, c.relnamespace, c.relowner, c.relkind, c.relpersistence, c.relispartition,
           c.relrowsecurity, c.relforcerowsecurity, c.relhasrules
    FROM pg_catalog.pg_class c JOIN n ON c.relnamespace=n.oid
    WHERE c.relname='telegram_bot_gate'
), delivery AS MATERIALIZED (
    SELECT c.relname FROM pg_catalog.pg_class c JOIN n ON c.relnamespace=n.oid
    WHERE c.relname IN ('project_delivery','project_delivery_version')
)
SELECT CASE WHEN NOT EXISTS(SELECT FROM gate) AND NOT EXISTS(SELECT FROM delivery) THEN 'local'
 WHEN EXISTS(SELECT FROM delivery WHERE relname='project_delivery')
   AND EXISTS (SELECT FROM gate g JOIN n ON g.relnamespace=n.oid
       WHERE g.relowner=n.nspowner AND g.relkind='r' AND g.relpersistence='p' AND NOT g.relispartition
         AND NOT (g.relrowsecurity OR g.relforcerowsecurity OR g.relhasrules)
         AND NOT EXISTS (SELECT FROM pg_catalog.pg_trigger t WHERE t.tgrelid=g.oid AND NOT t.tgisinternal)
         AND pg_catalog.has_schema_privilege(n.oid,'USAGE')
         AND pg_catalog.has_table_privilege(g.oid,'SELECT')
         AND pg_catalog.has_table_privilege(g.oid,'INSERT')
         AND (SELECT count(*)=2 FROM pg_catalog.pg_attribute a
              WHERE a.attrelid=g.oid AND a.attnum>0 AND NOT a.attisdropped
                AND a.attname IN ('not_before','active_nonce')
                AND pg_catalog.has_column_privilege(g.oid,a.attnum,'UPDATE')))
 THEN 'shared' ELSE 'unavailable' END`

func botGateMode(ctx context.Context, db *sql.DB) (string, error) {
	if ctx == nil || db == nil {
		return "", ErrStore
	}
	bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var mode string
	if err := db.QueryRowContext(bounded, botGateModeSQL).Scan(&mode); err != nil {
		return "", ErrStore
	}
	return mode, nil
}

func OpenBotSendGate(ctx context.Context, db *sql.DB) (*BotSendGate, error) {
	mode, err := botGateMode(ctx, db)
	if err != nil || (mode != "shared" && mode != "local") {
		return nil, ErrStore
	}
	return &BotSendGate{db: db, shared: mode == "shared"}, nil
}

// Reserve holds a positive physical bot ID before the caller commits its
// command effect and begins HTTP. A blocked reservation must leave the inbox
// untouched. Release even when there was no HTTP or a preceding step failed.
func (g *BotSendGate) Reserve(ctx context.Context, botID int64) (*BotSendReservation, bool, error) {
	if g == nil || g.db == nil || ctx == nil || botID <= 0 || botID >= 1<<52 {
		return nil, false, ErrStore
	}
	if !g.shared {
		// A runtime that missed the coordinated restart must stop sending once
		// the delivery objects appear. Provision only with command traffic stopped.
		mode, err := botGateMode(ctx, g.db)
		if err != nil || mode != "local" {
			return nil, false, ErrStore
		}
		return &BotSendReservation{}, true, nil
	}
	return reserveBotSend(ctx, g.db, botID)
}

func reserveBotSend(ctx context.Context, db *sql.DB, botID int64) (*BotSendReservation, bool, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return nil, false, ErrStore
	}
	nonce := hex.EncodeToString(b[:])
	bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	res, err := db.ExecContext(bounded, acquireBot, botID, nonce)
	if err != nil {
		return nil, false, ErrStore
	}
	n, err := res.RowsAffected()
	if err != nil || n > 1 {
		return nil, false, ErrStore
	}
	if n == 0 {
		return nil, false, nil
	}
	return &BotSendReservation{db: db, nonce: nonce}, true, nil
}

// Finish commits the provider pause even if the send's context expired after
// Telegram answered. A malformed 429 creates the same indefinite hold as
// project delivery. With no outbound message and no 429, release immediately.
func (r *BotSendReservation) Finish(ctx context.Context, attempted, rateLimited bool, retrySeconds int) error {
	if r == nil || ctx == nil {
		return ErrStore
	}
	if r.db == nil {
		return nil
	}
	code, pause := commandResult(attempted, rateLimited, retrySeconds)
	return r.finish(ctx, code, pause)
}

func commandResult(attempted, rateLimited bool, retrySeconds int) (string, time.Duration) {
	code, pause := "gate_unused", time.Duration(0)
	switch {
	case rateLimited && retrySeconds >= 1 && retrySeconds <= 86400:
		code, pause = "rate_limited", time.Duration(retrySeconds)*time.Second
	case rateLimited:
		code = "rate_limit_unknown"
	case attempted:
		code = "command_send"
	}
	return code, pause
}

func (r *BotSendReservation) finish(ctx context.Context, code string, pause time.Duration) error {
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return finishReservation(bounded, r.db, r.nonce, code, pause)
}

// FinishFlood joins the command receiver's local pause transaction. The
// caller commits both records or neither, including a malformed deadline.
func (r *BotSendReservation) FinishFlood(ctx context.Context, tx *sql.Tx, retrySeconds int) error {
	if r == nil || tx == nil || ctx == nil {
		return ErrStore
	}
	if r.db == nil {
		return nil
	} // local-only installation
	code, delay := commandResult(true, true, retrySeconds)
	return finishReservation(ctx, tx, r.nonce, code, delay)
}

func finishReservation(ctx context.Context, q interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, nonce, code string, pause time.Duration) error {
	res, err := q.ExecContext(ctx, finishBot, nonce, code, pause.Milliseconds())
	if err != nil {
		return ErrStore
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return ErrStore
	}
	return nil
}
