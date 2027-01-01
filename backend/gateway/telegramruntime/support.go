package telegramruntime

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/checkoutsupport"
	"github.com/smisla-net/huetix/backend/gateway/telegramdelivery"
	"github.com/smisla-net/huetix/backend/gateway/telegramsettings"
)

// EnableSupport is called at startup after admitting both independent stores.
// No customer content enters the payment outbox or the Telegram command bot.
func (r *Runtime) EnableSupport(ctx context.Context, store *checkoutsupport.PostgresStore) error {
	if r == nil || r.API == nil || r.db == nil || r.owner == "" || r.worker.Resolve == nil || r.worker.Transport == nil || store == nil {
		return ErrUnavailable
	}
	boot, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if !store.NotificationsAvailable(boot) {
		return ErrUnavailable
	}
	gate, err := telegramdelivery.OpenBotSendGate(boot, r.db)
	if err != nil {
		return ErrUnavailable
	}
	r.API.SupportAvailable = func(ctx context.Context, project string) bool {
		bounded, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		enabled, err := store.OperatorWebPolicy(bounded, project)
		return err == nil && enabled && store.NotificationsAvailable(bounded)
	}
	r.support = &supportAlerts{db: r.db, owner: r.owner, store: store, gate: gate, resolve: r.worker.Resolve, send: r.worker.Transport.Support}
	return nil
}

type routeKey struct{ project, destination string }
type supportAlerts struct {
	db      *sql.DB
	owner   string
	store   *checkoutsupport.PostgresStore
	gate    *telegramdelivery.BotSendGate
	resolve telegramdelivery.ResolveFunc
	send    func(context.Context, telegramdelivery.Route, telegramdelivery.Token, string, time.Time, int64) telegramdelivery.Outcome
	cursor  routeKey
}

// The cursor is an optimization only. The durable source is the web
// transcript plus a receipt per burst and verified destination. Unsubscribed
// projects and unverified destinations incur no support DB calls.
func (a *supportAlerts) page(ctx context.Context) ([]routeKey, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT s.project_id,d->>'ID' FROM huetix_notify.project_settings s
 JOIN huetix_m0.projects p ON p.id=s.project_id
 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(s.document->'Routes')='array'
   THEN s.document->'Routes' ELSE '[]'::jsonb END) d
 WHERE p.owner_username=$1 AND d @> '{"Active":true,"SupportMessage":true}'::jsonb
 AND (s.project_id COLLATE "C",(d->>'ID') COLLATE "C")>($2,$3)
 ORDER BY s.project_id COLLATE "C",(d->>'ID') COLLATE "C" LIMIT 8`, a.owner, a.cursor.project, a.cursor.destination)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rows.Close()
	var keys []routeKey
	for rows.Next() {
		var k routeKey
		if err := rows.Scan(&k.project, &k.destination); err != nil {
			return nil, ErrUnavailable
		}
		keys = append(keys, k)
	}
	if rows.Err() != nil {
		return nil, ErrUnavailable
	}
	return keys, nil
}

func (a *supportAlerts) run(ctx context.Context, report func()) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := a.once(bounded)
		cancel()
		if err != nil && ctx.Err() == nil && report != nil && time.Since(last) >= time.Minute {
			last = time.Now()
			report()
		}
	}
}

// Process at most one POST per tick. Advance even past a revoked, busy,
// malformed or failing route so one tenant cannot block the other projects.
func (a *supportAlerts) once(ctx context.Context) error {
	keys, err := a.page(ctx)
	if err != nil {
		return err
	}
	for _, k := range keys {
		a.cursor = k
		posted, err := a.process(ctx, k)
		if err != nil || posted {
			return err
		}
	}
	if len(keys) < 8 {
		a.cursor = routeKey{}
	}
	return nil
}

func (a *supportAlerts) target(ctx context.Context, db telegramsettings.DBTX, k routeKey) (telegramdelivery.Route, checkoutsupport.NotificationTarget, error) {
	var route telegramdelivery.Route
	var target checkoutsupport.NotificationTarget
	snap, err := telegramsettings.LoadOwned(ctx, db, k.project, a.owner)
	if errors.Is(err, telegramsettings.ErrNotFound) {
		return route, target, telegramdelivery.ErrRevoked
	}
	if err != nil {
		return route, target, ErrUnavailable
	}
	for _, d := range snap.Routes {
		if d.ID != k.destination {
			continue
		}
		current, bot, err := snap.Resolve(k.project, telegramsettings.SupportMessage, d.ID, d.SupportRevision)
		if err != nil {
			return route, target, telegramdelivery.ErrRevoked
		}
		route = telegramdelivery.Route{
			Identity: telegramdelivery.Identity{ProjectID: k.project, DestinationID: d.ID, Kind: telegramsettings.SupportMessage, Revision: d.SupportRevision},
			BotMode:  bot.Mode, BotID: bot.ID, CredentialGeneration: bot.Generation, ChatID: current.ChatID, ThreadID: current.ThreadID, Locale: current.Locale,
		}
		target.Project = k.project
		target.Since = time.UnixMicro(d.SupportSince).UTC()
		// The locale changes rendering, never the destination or receipt.
		// Include the complete endpoint identity, never the token. This also
		// prevents an edit being redirected after disabling and re-enabling.
		target.RouteKey = sha256.Sum256([]byte(fmt.Sprintf("support-v1|%q|%q|%d|%d|%q|%d|%d|%d|%d",
			k.project, d.ID, d.SupportRevision, d.SupportSince, bot.Mode, bot.ID, bot.Generation, d.ChatID, d.ThreadID)))
		return route, target, nil
	}
	return route, target, telegramdelivery.ErrRevoked
}

// SaveOwned serializes every activation, mute and revocation on this same
// project row. Recheck under that lock while committing the support claim.
// Neither database transaction is held over a Telegram request.
func (a *supportAlerts) claim(ctx context.Context, k routeKey, r telegramdelivery.Route, t checkoutsupport.NotificationTarget, n checkoutsupport.Notification) (checkoutsupport.Notification, bool, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return n, false, ErrUnavailable
	}
	defer tx.Rollback()
	var id string
	err = tx.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 AND owner_username=$2 FOR SHARE`, k.project, a.owner).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return n, false, nil
	}
	if err != nil {
		return n, false, ErrUnavailable
	}
	route, target, err := a.target(ctx, tx, k)
	if errors.Is(err, telegramdelivery.ErrRevoked) {
		return n, false, nil
	}
	if err != nil || route != r || target != t {
		return n, false, err
	}
	fresh, ok, err := a.store.BeginNotification(ctx, n)
	if err != nil || !ok {
		return n, false, err
	}
	if tx.Commit() != nil {
		return n, false, ErrUnavailable
	}
	return fresh, true, nil
}

func (a *supportAlerts) process(ctx context.Context, k routeKey) (bool, error) {
	r, t, err := a.target(ctx, a.db, k)
	if errors.Is(err, telegramdelivery.ErrRevoked) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	n, ok, err := a.store.PendingNotification(ctx, t)
	if err != nil || !ok {
		return false, err
	}
	resolved, token, err := a.resolve(ctx, r.Identity)
	if errors.Is(err, telegramdelivery.ErrRevoked) {
		return false, nil
	}
	if err != nil || r != resolved {
		return false, ErrUnavailable
	}
	reservation, ok, err := a.gate.Reserve(ctx, r.BotID)
	if err != nil || !ok {
		return false, err
	}
	n, ok, err = a.claim(ctx, k, r, t, n)
	if err != nil || !ok || ctx.Err() != nil {
		return false, errors.Join(err, reservation.Finish(ctx, false, false, 0))
	}
	out := a.send(ctx, r, token, n.Reference, n.At, n.EditID)
	rateLimited := out.Code == "rate_limited" || out.Code == "rate_limit_unknown" || out.Code == "rate_limit_unusable"
	gateErr := reservation.Finish(ctx, true, rateLimited, int(out.RetryAfter/time.Second))
	receipt, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	err = a.store.FinishNotification(receipt, n, out.State, out.MessageID, out.RetryAfter)
	if err != nil || gateErr != nil || out.State == telegramdelivery.Failed || out.State == telegramdelivery.Unknown {
		return true, ErrUnavailable
	}
	return true, nil
}
