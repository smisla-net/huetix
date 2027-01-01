// Package telegramteststore records operator-initiated synthetic tests.
// It has no transport, retry loop, token, or access to payment facts.
package telegramteststore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/telegramsettings"
)

type AttemptID = string

type Scope struct{ ProjectID, DestinationID, Actor string }

var (
	ErrRate        = errors.New("telegram synthetic test temporarily rate limited")
	projectPattern = regexp.MustCompile(`^prj_[0-9a-f]{32}$`)
	routePattern   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)
	attemptPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

func (s Scope) valid() bool {
	return projectPattern.MatchString(s.ProjectID) && routePattern.MatchString(s.DestinationID) &&
		len(s.Actor) > 0 && len(s.Actor) <= 256 && strings.IndexByte(s.Actor, 0) < 0 && utf8.ValidString(s.Actor)
}

// ReserveTx persists a tombstone BEFORE any network send. Caller holds the
// current project's settings/auth lock, generated c from that snapshot, and
// must successfully commit before sending (never send after unknown COMMIT).
// Pending tests expire; no component retries them or treats them as accepted.
// Admission serializes per physical bot then per project/destination.
func ReserveTx(ctx context.Context, tx *sql.Tx, c telegramsettings.Challenge) (AttemptID, error) {
	s := Scope{c.ProjectID, c.DestinationID, c.Actor}
	if tx == nil || !s.valid() || c.Revision <= 0 || (c.Bot.Mode != telegramsettings.Global && c.Bot.Mode != telegramsettings.Project) ||
		c.Bot.ID <= 0 || c.Bot.Generation <= 0 || c.ChatID == 0 || c.ChatID < -(1<<52-1) || c.ChatID > 1<<52-1 ||
		c.ThreadID < 0 || c.ThreadID > 1<<31-1 || c.ExpiresAt.Sub(c.IssuedAt) != telegramsettings.ChallengeTTL ||
		c.IssuedAt.IsZero() || c.AcceptedMessageID != 0 || c.Digest == ([32]byte{}) {
		return "", telegramsettings.ErrInvalid
	}
	var random [16]byte
	if _, e := rand.Read(random[:]); e != nil {
		return "", e
	}
	id := hex.EncodeToString(random[:])
	if _, e := tx.ExecContext(ctx, `INSERT INTO huetix_notify.test_bot_admission VALUES($1,'{}') ON CONFLICT (bot_id) DO NOTHING`, c.Bot.ID); e != nil {
		return "", e
	}
	var bot int64
	if e := tx.QueryRowContext(ctx, `SELECT bot_id FROM huetix_notify.test_bot_admission WHERE bot_id=$1 FOR UPDATE`, c.Bot.ID).Scan(&bot); e != nil {
		return "", e
	}
	var now time.Time
	var recent, hourly int
	e := tx.QueryRowContext(ctx, `WITH n AS MATERIALIZED (SELECT clock_timestamp() t)
	  SELECT n.t,count(*) FILTER(WHERE item>n.t-interval '1 minute'),count(*) FILTER(WHERE item>n.t-interval '1 hour')
	  FROM n CROSS JOIN huetix_notify.test_bot_admission b LEFT JOIN LATERAL unnest(b.admitted_at) item ON true
	  WHERE b.bot_id=$1 GROUP BY n.t`, bot).Scan(&now, &recent, &hourly)
	if e != nil {
		return "", e
	}
	if c.IssuedAt.After(now.Add(time.Second)) || c.IssuedAt.Before(now.Add(-time.Minute)) {
		return "", telegramsettings.ErrUnverified
	}
	if recent >= 4 || hourly >= 20 {
		return "", ErrRate
	}
	e = tx.QueryRowContext(ctx, `INSERT INTO huetix_notify.test_challenges AS current
	  (project_id,destination_id,actor,attempt_id,route_revision,bot_mode,bot_id,bot_generation,chat_id,thread_id,issued_at,expires_at,admitted_at,digest,state)
	  VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,'pending')
	  ON CONFLICT (project_id,destination_id) DO UPDATE SET
	  actor=EXCLUDED.actor,attempt_id=EXCLUDED.attempt_id,route_revision=EXCLUDED.route_revision,
	  bot_mode=EXCLUDED.bot_mode,bot_id=EXCLUDED.bot_id,bot_generation=EXCLUDED.bot_generation,
	  chat_id=EXCLUDED.chat_id,thread_id=EXCLUDED.thread_id,issued_at=EXCLUDED.issued_at,expires_at=EXCLUDED.expires_at,
	  admitted_at=EXCLUDED.admitted_at,digest=EXCLUDED.digest,state='pending',message_id=0
	  WHERE current.admitted_at<=EXCLUDED.admitted_at-interval '30 seconds' RETURNING attempt_id`,
		s.ProjectID, s.DestinationID, s.Actor, id, c.Revision, c.Bot.Mode, bot, c.Bot.Generation, c.ChatID, c.ThreadID, c.IssuedAt.UTC(), c.ExpiresAt.UTC(), now, c.Digest[:]).Scan(&id)
	if errors.Is(e, sql.ErrNoRows) {
		return "", ErrRate
	}
	if e != nil {
		return "", e
	}
	if _, e = tx.ExecContext(ctx, `UPDATE huetix_notify.test_bot_admission SET admitted_at=ARRAY(
	       SELECT item FROM unnest(admitted_at) item WHERE item>$2::timestamptz-interval '1 hour' ORDER BY item
	    ) || $2::timestamptz WHERE bot_id=$1`, bot, now); e != nil {
		return "", e
	}
	return id, nil
}

func load(ctx context.Context, tx *sql.Tx, id AttemptID, s Scope, want string) (telegramsettings.Challenge, time.Time, error) {
	var c telegramsettings.Challenge
	var digest []byte
	var now time.Time
	if tx == nil || !s.valid() || !attemptPattern.MatchString(id) {
		return c, now, telegramsettings.ErrUnverified
	}
	e := tx.QueryRowContext(ctx, `SELECT project_id,destination_id,actor,route_revision,bot_mode,bot_id,bot_generation,chat_id,thread_id,
	  issued_at,expires_at,digest,message_id
	  FROM huetix_notify.test_challenges WHERE (project_id,destination_id,actor,attempt_id,state)=($1,$2,$3,$4,$5) FOR UPDATE`,
		s.ProjectID, s.DestinationID, s.Actor, id, want).
		Scan(&c.ProjectID, &c.DestinationID, &c.Actor, &c.Revision, &c.Bot.Mode, &c.Bot.ID, &c.Bot.Generation, &c.ChatID, &c.ThreadID,
			&c.IssuedAt, &c.ExpiresAt, &digest, &c.AcceptedMessageID)
	if errors.Is(e, sql.ErrNoRows) {
		return c, now, telegramsettings.ErrUnverified
	}
	if e != nil {
		return c, now, e
	}
	if e = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); e != nil {
		return c, now, e
	}
	if !now.Before(c.ExpiresAt) || len(digest) != 32 {
		return c, now, telegramsettings.ErrUnverified
	}
	copy(c.Digest[:], digest)
	return c, now, nil
}

// CheckPending checks pre-send eligibility under the caller's project write
// lock and freshly loaded settings. It does not reserve another attempt,
// record a Telegram receipt or allow a replay. Release both database locks
// before the one outbound call, then use RecordAccepted with a new snapshot.
func CheckPending(ctx context.Context, tx *sql.Tx, id AttemptID, scope Scope, current telegramsettings.Snapshot) error {
	c, now, err := load(ctx, tx, id, scope, "pending")
	if err != nil {
		return err
	}
	if current.ProjectID != c.ProjectID || current.Revision < c.Revision ||
		current.Bot != c.Bot || c.AcceptedMessageID != 0 || now.Before(c.IssuedAt) ||
		c.ExpiresAt.Sub(c.IssuedAt) != telegramsettings.ChallengeTTL {
		return telegramsettings.ErrUnverified
	}
	// A synthetic test is legitimate while a route is not yet verified.
	// Disabling/rotating a route changes its revision; unrelated settings
	// changes need not invalidate an otherwise current test.
	for _, route := range current.Routes {
		if route.ID == c.DestinationID && route.Revision == c.Revision &&
			route.ChatID == c.ChatID && route.ThreadID == c.ThreadID {
			return nil
		}
	}
	return telegramsettings.ErrUnverified
}

// RecordAccepted is only for proven Telegram receipts, never browser input.
// Use the new current snapshot after the send and the caller's project lock.
func RecordAccepted(ctx context.Context, tx *sql.Tx, id AttemptID, s Scope, current telegramsettings.Snapshot, chat, thread, messageID int64) error {
	c, now, e := load(ctx, tx, id, s, "pending")
	if e != nil {
		return e
	}
	accepted, e := current.Accepted(c, chat, thread, messageID, now)
	if e != nil {
		return e
	}
	return transition(ctx, tx, id, s, "pending", "accepted", accepted.AcceptedMessageID)
}

// RecordFailed may close a pending attempt after a send failure. In particular
// unknown network outcomes must not become eligible proof, even if the message
// was delivered. A database error can leave pending; it is also unconfirmable.
func RecordFailed(ctx context.Context, tx *sql.Tx, id AttemptID, s Scope, ambiguous bool) error {
	state := "failed"
	if ambiguous {
		state = "ambiguous"
	}
	return transition(ctx, tx, id, s, "pending", state, 0)
}

// Consume verifies the exact accepted challenge for the exact current route.
// Persist the returned settings CAS, new bindings and verification audit in
// THIS transaction; if any later step fails, roll back consumption too.
func Consume(ctx context.Context, tx *sql.Tx, id AttemptID, s Scope, expected int64, current telegramsettings.Snapshot, presented string) (telegramsettings.Snapshot, error) {
	c, now, e := load(ctx, tx, id, s, "accepted")
	if e != nil {
		return telegramsettings.Snapshot{}, e
	}
	next, e := current.Confirm(expected, c, s.Actor, presented, now)
	if e != nil {
		return telegramsettings.Snapshot{}, e
	}
	if e = transition(ctx, tx, id, s, "accepted", "consumed", 0); e != nil {
		return telegramsettings.Snapshot{}, e
	}
	return next, nil
}

func transition(ctx context.Context, tx *sql.Tx, id AttemptID, s Scope, from, to string, messageID int64) error {
	if tx == nil || !s.valid() || !attemptPattern.MatchString(id) {
		return telegramsettings.ErrUnverified
	}
	res, e := tx.ExecContext(ctx, `UPDATE huetix_notify.test_challenges SET state=$5,message_id=$6,
	  digest=CASE WHEN $5='accepted' THEN digest ELSE NULL END
	  WHERE (project_id,destination_id,actor,attempt_id,state)=($1,$2,$3,$4,$7)`, s.ProjectID, s.DestinationID, s.Actor, id, to, messageID, from)
	if e != nil {
		return e
	}
	n, e := res.RowsAffected()
	if e != nil {
		return e
	}
	if n != 1 {
		return telegramsettings.ErrUnverified
	}
	return nil
}

// PruneExpired deletes a bounded batch of expired challenge tombstones. Call
// from optional maintenance, outside any owner transaction. An expired
// challenge is already unusable, whether or not cleanup has run.
func PruneExpired(ctx context.Context, db *sql.DB, limit int) (int64, error) {
	if db == nil || limit < 1 || limit > 128 {
		return 0, telegramsettings.ErrInvalid
	}
	res, err := db.ExecContext(ctx, `WITH victims AS MATERIALIZED (
	    SELECT project_id,destination_id FROM huetix_notify.test_challenges
	    WHERE expires_at<=now() ORDER BY expires_at LIMIT $1 FOR UPDATE SKIP LOCKED
	  )
	  DELETE FROM huetix_notify.test_challenges c USING victims v
	  WHERE c.project_id=v.project_id AND c.destination_id=v.destination_id`, limit)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
