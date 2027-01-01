package tronscan

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/tron"
)

// BindPreviewQuotaHold uses the same already-migrated health row and grants
// as financial-source backoff. It is not a watch, receipt or issuance API.
func BindPreviewQuotaHold(db *sql.DB, src *tron.Client) {
	if db == nil || src == nil {
		return
	}
	src.BindPreviewQuota429(func(ctx context.Context, delay time.Duration) error {
		return rememberPreviewQuotaHold(ctx, db, delay)
	})
}

func rememberPreviewQuotaHold(ctx context.Context, db *sql.DB, delay time.Duration) error {
	if delay < 5*time.Second || delay > 24*time.Hour {
		return errors.New("invalid TRON quota cooldown")
	}
	// An arriving response still counts if the preview request has been
	// canceled. Bound this best effort independently; an unacknowledged
	// database outcome cannot undo an existing lease, deadline or local hold.
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), 750*time.Millisecond)
	defer cancel()
	var acknowledged bool
	err := db.QueryRowContext(bounded, `WITH observed AS MATERIALIZED (
		SELECT clock_timestamp()+$1::bigint*interval '1 millisecond' AS deadline
	), extended AS (
		UPDATE huetix_m0.tron_scan_health h SET retry_at=observed.deadline,last_error='provider_backoff'
		FROM observed WHERE h.singleton AND NOT h.held AND h.retry_at<observed.deadline
		RETURNING h.singleton
	)
	SELECT EXISTS(SELECT FROM extended) OR EXISTS(
		SELECT FROM huetix_m0.tron_scan_health h CROSS JOIN observed
		WHERE h.singleton AND (h.held OR h.retry_at>=observed.deadline))`, delay.Milliseconds()).Scan(&acknowledged)
	if err != nil || !acknowledged || bounded.Err() != nil {
		return errors.New("TRON preview quota cooldown unconfirmed")
	}
	return nil
}

func (w *Worker) hasWork(ctx context.Context) (bool, error) {
	var ok bool
	e := w.DB.QueryRowContext(ctx, `SELECT (NOT h.held AND h.retry_at<=clock_timestamp()) AND (
 EXISTS(SELECT FROM huetix_m0.tron_scan_tracks t JOIN huetix_m0.tron_scan_watch w USING(method,recipient_hex)
 WHERE NOT w.held AND w.lease_until<=clock_timestamp() AND t.next_due<=clock_timestamp()
 AND (t.page_lo IS NOT NULL OR t.origin_ms < floor(extract(epoch FROM clock_timestamp())*1000)::bigint-30000))
 OR EXISTS(SELECT FROM huetix_m0.tron_receipt_jobs j JOIN huetix_m0.tron_scan_watch w USING(method,recipient_hex)
 WHERE NOT w.held AND w.lease_until<=clock_timestamp() AND j.state='pending' AND j.next_due<=clock_timestamp()))
 FROM huetix_m0.tron_scan_health h WHERE singleton`).Scan(&ok)
	return ok, e
}
func (w *Worker) boundary(ctx context.Context) (tron.Header, error) {
	// The quota deadline survives recovery by another worker. Measure the
	// start of this read on the same clock, before performing provider I/O.
	var started time.Time
	var open, reusable bool
	err := w.DB.QueryRowContext(ctx, `SELECT statement_timestamp(),
 NOT held AND retry_at<=statement_timestamp(),
 last_error='' AND retry_at<=$1 AND head_height=$2 AND head_ms=$3 AND head_id=$4
 FROM huetix_m0.tron_scan_health WHERE singleton`, w.cacheStarted, w.cache.Number, w.cache.TimeMS, w.cache.ID).Scan(&started, &open, &reusable)
	if err != nil {
		return tron.Header{}, err
	}
	if !open {
		return tron.Header{}, errors.New("TRON provider held or cooling down")
	}
	if reusable && time.Now().Before(w.cacheUntil) {
		return w.cache, nil
	}
	h, e := w.Source.Head(ctx)
	if e != nil {
		// Use the same shared provider-delay gate as page and receipt errors;
		// a late typed refusal may extend the current cooldown.
		reason := "head_unavailable"
		var denied *tron.HTTPError
		if errors.As(e, &denied) && denied.RetryDelay() > 0 {
			reason = "provider_backoff"
		}
		return h, errors.Join(e, w.noteFailure(ctx, reason, backoff(1, e)))
	}
	if h.Number <= 0 || h.TimeMS <= 30000 || !canonHash.MatchString(h.ID) {
		return h, errors.Join(errors.New("invalid TRON solidified head"), w.noteFailure(ctx, "invalid_head", time.Minute))
	}
	t, e := w.DB.BeginTx(ctx, nil)
	if e != nil {
		return h, e
	}
	defer t.Rollback()
	var n, ms int64
	var id string
	var held, allowed bool
	e = t.QueryRowContext(ctx, `SELECT head_height,head_ms,head_id,held,retry_at<=clock_timestamp() AND retry_at<=$1 FROM huetix_m0.tron_scan_health WHERE singleton FOR UPDATE`, started).Scan(&n, &ms, &id, &held, &allowed)
	if e != nil {
		return h, e
	}
	if held || !allowed {
		return h, errors.New("TRON provider held or cooling down")
	}
	hard := n == h.Number && (id != h.ID || ms != h.TimeMS)
	if hard || n > h.Number || ms > h.TimeMS {
		_, e = t.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_health SET last_error='regressed_or_conflicting_head',retry_at=clock_timestamp()+interval '10 seconds',held=$1 WHERE singleton`, hard)
		if e != nil {
			return h, e
		}
		return h, errors.Join(errors.New("TRON solidified boundary regressed or conflicted"), t.Commit())
	}
	_, e = t.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_health SET head_height=$1,head_ms=$2,head_id=$3,checked_at=clock_timestamp(),last_error='' WHERE singleton`, h.Number, h.TimeMS, h.ID)
	if e != nil {
		return h, e
	}
	if e = t.Commit(); e != nil {
		return h, e
	}
	observed := time.Now()
	w.headObserved.Store(&observed)
	w.cache = h
	w.cacheStarted = started
	w.cacheUntil = observed.Add(3 * time.Second)
	if w.workspace {
		// Allow adjacent method pages to share one committed boundary.
		// This is an absolute deadline, never extended on a cache hit.
		w.cacheUntil = observed.Add(10 * time.Second)
	}
	return h, nil
}

// ProviderState is an installation diagnostic, separate from invoice
// readiness. Unheld watches produce their own evidence through the scanner.
// When all watches are held or absent, a check may use the same worker
// and paced client to qualify the source.
func (w *Worker) ProviderState(ctx context.Context, refresh bool) (string, error) {
	state, probe, err := w.providerState(ctx)
	if err != nil || !refresh || !probe || !w.mu.TryLock() {
		return state, err
	}
	defer w.mu.Unlock()
	state, probe, err = w.providerState(ctx)
	if err != nil || !probe {
		return state, err
	}
	// The gate and I/O use the same source and health path as Step. No
	// database transaction stays open across the provider request.
	_, err = w.boundary(ctx)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "unavailable", nil
	}
	state, _, err = w.providerState(ctx)
	return state, err
}

func (w *Worker) providerState(ctx context.Context) (state string, probe bool, err error) {
	var watching, blocked, failed, fresh, recentHead bool
	err = w.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_m0.tron_scan_watch WHERE NOT held),
  held OR retry_at>clock_timestamp(), last_error<>'',
  coalesce(checked_at BETWEEN clock_timestamp()-interval '60 seconds' AND clock_timestamp()+interval '5 seconds',false),
  head_ms BETWEEN floor(extract(epoch FROM clock_timestamp())*1000)::bigint-300000
              AND floor(extract(epoch FROM clock_timestamp())*1000)::bigint+5000
  FROM huetix_m0.tron_scan_health WHERE singleton`).Scan(&watching, &blocked, &failed, &fresh, &recentHead)
	if err != nil {
		return "", false, err
	}
	if blocked {
		return "unavailable", false, nil
	}
	at := w.headObserved.Load()
	if !failed && fresh && recentHead && at != nil && time.Since(*at) < time.Minute {
		return "ready", !watching && time.Since(*at) >= 35*time.Second, nil
	}
	if failed || at != nil {
		return "unavailable", !watching, nil
	}
	return "pending", !watching, nil
}

func (w *Worker) noteFailure(ctx context.Context, reason string, d time.Duration) error {
	w.cacheUntil = time.Time{}
	w.headObserved.Store(nil)
	// A request that started before another worker recorded a provider
	// cooldown may finish later. A generic failure must not replace that
	// active reason or change its deadline. A provider delay may only extend it.
	_, e := w.DB.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_health
 SET last_error=$1,retry_at=greatest(retry_at,clock_timestamp()+$2::bigint*interval '1 millisecond')
 WHERE singleton AND NOT held
 AND ($1='provider_backoff' OR last_error<>'provider_backoff' OR retry_at<=clock_timestamp())`, reason, d.Milliseconds())
	return e
}
func (w *Worker) sourceFailure(ctx context.Context, c *claim, reason string, src error, restart bool) error {
	d := backoff(c.tries+1, src)
	var he *tron.HTTPError
	if errors.As(src, &he) && he.RetryDelay() > 0 {
		// Write global first: even a crash before the individual failure commit
		// must not let other watches consume the same exhausted endpoint quota.
		// The shared provider gate uses the first-attempt floor and the
		// provider's own delay. This track's attempts only pace this track.
		e := w.noteFailure(ctx, "provider_backoff", backoff(1, he))
		if e == nil && he.Status == http.StatusTooManyRequests {
			// The provider deadline belongs to the current credentials, not
			// to this history or receipt job. A validated credential change
			// may release that fence while leaving the job's local retry and
			// failure evidence intact.
			d = backoff(c.tries+1, nil)
		}
		return errors.Join(src, e, w.fail(ctx, c, reason, d, restart))
	}
	return w.fail(ctx, c, reason, d, restart)
}

type crossFacts struct{ m, a string }

func (e *crossFacts) Error() string { return "global TRON event conflict" }

// An immutable global key was observed with a different recipient. Never
// reassign old history. Lock both watch rows in one stable order, independent
// of the lease order, and make the incident visible to both settlement lanes.
func (w *Worker) holdBoth(ctx context.Context, c *claim, old *crossFacts) error {
	w.invalidateObservation(c, &claim{m: old.m, a: old.a})
	t, e := w.DB.BeginTx(ctx, &sql.TxOptions{})
	if e != nil {
		return e
	}
	defer t.Rollback()
	rows, e := t.QueryContext(ctx, `SELECT method,recipient_hex FROM huetix_m0.tron_scan_watch
 WHERE (method=$1 AND recipient_hex=$2) OR (method=$3 AND recipient_hex=$4)
 ORDER BY method,recipient_hex FOR UPDATE`, c.m, c.a, old.m, old.a)
	if e != nil {
		return e
	}
	type key struct{ m, a string }
	var keys []key
	for rows.Next() {
		var k key
		if e = rows.Scan(&k.m, &k.a); e != nil {
			rows.Close()
			return e
		}
		keys = append(keys, k)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	for _, k := range keys {
		_, e = t.ExecContext(ctx, `INSERT INTO huetix_m0.tron_scan_incidents(method,recipient_hex,tx_id,reason) VALUES($1,$2,$3,'immutable_receipt_conflict') ON CONFLICT DO NOTHING`, k.m, k.a, c.tx)
		if e != nil {
			return e
		}
		_, e = t.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_watch SET held=true,last_error='immutable_receipt_conflict',generation=generation+1,lease_until='-infinity' WHERE method=$1 AND recipient_hex=$2`, k.m, k.a)
		if e != nil {
			return e
		}
	}
	return t.Commit()
}
