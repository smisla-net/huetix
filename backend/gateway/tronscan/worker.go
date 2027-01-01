// Package tronscan schedules durable, bounded discovery and receipt work.
// Enumerating all current index pages never proves absence of a transfer.
package tronscan

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/tron"
)

//go:embed schema.sql
var SchemaSQL string

//go:embed grants.sql
var GrantsSQL string

// The provider is a single genesis-verified, qualified mainnet profile.
type Source interface {
	Head(context.Context) (tron.Header, error)
	HistoryPage(context.Context, string, string, int64, int64, string) (tron.Page, error)
	Resolve(context.Context, string, string, string, tron.Header) (tron.Resolution, error)
}

const (
	defaultForwardPoll   = 10 * time.Second
	observationFreshness = 90 * time.Second
)

// A prefix is useful only for this worker and this exact next page. Retain
// a digest, not the opaque provider continuation itself.
type forwardObservation struct {
	epoch    uint64
	readyAt  time.Time
	prefixAt time.Time
	lo, hi   int64
	page     int64
	nextHash [32]byte
}

type Worker struct {
	mu           sync.Mutex
	cache        tron.Header
	cacheStarted time.Time
	cacheUntil   time.Time
	headObserved atomic.Pointer[time.Time]
	forwardPoll  time.Duration
	workspace    bool
	DB           *sql.DB
	Source       Source

	// Issuance evidence belongs to this process and this source. Keep a
	// separate short critical section: HTTP must not wait for scanner I/O.
	observationMu     sync.RWMutex
	observedForward   map[[2]string]forwardObservation
	pruneObservations time.Time
	lastEpoch         uint64 // protected by observationMu; never reset on a clear
}

func NewWorker(db *sql.DB, s Source) *Worker {
	return &Worker{DB: db, Source: s}
}

// NewWorkerWithForwardPoll changes only the delay after completing a forward
// window at the current safe boundary. Keep the opt-in at or below 30 seconds
// to preserve scheduling margin inside Ready's 90-second watch freshness
// requirement. This is not a guarantee of readiness under external load.
func NewWorkerWithForwardPoll(db *sql.DB, s Source, seconds int) (*Worker, error) {
	if seconds < 10 || seconds > 30 {
		return nil, errors.New("TRON forward poll interval must be 10–30 seconds")
	}
	w := NewWorker(db, s)
	w.forwardPoll = time.Duration(seconds) * time.Second
	return w, nil
}

func (w *Worker) forwardDelay() time.Duration {
	if w.forwardPoll == 0 {
		return defaultForwardPoll
	}
	return w.forwardPoll
}

// ObservedForward reports a recent completed forward window from this worker.
// A new worker cannot reuse another process's durable scanner heartbeat for
// issuance. Historical reads, discovery and settlement do not consult this.
func (w *Worker) ObservedForward(method, recipient string) bool {
	return w.forwardEpoch(method, recipient) != 0
}

func (o forwardObservation) liveEpoch(now time.Time) uint64 {
	age := now.Sub(o.readyAt)
	if o.readyAt.IsZero() || age < 0 || age >= observationFreshness {
		return 0
	}
	return o.epoch
}

func (w *Worker) forwardEpoch(method, recipient string) uint64 {
	if w == nil {
		return 0
	}
	w.observationMu.RLock()
	defer w.observationMu.RUnlock()
	return w.observedForward[[2]string{method, recipient}].liveEpoch(time.Now())
}

// ObservedReady fences one durable readiness read with the same
// uninterrupted local observation. Never hold observationMu over database
// I/O. A fresh window after revocation can qualify only a subsequent read.
func (w *Worker) ObservedReady(ctx context.Context, db Querier, method, recipient string, now time.Time) (bool, error) {
	epoch := w.forwardEpoch(method, recipient)
	if epoch == 0 {
		return false, nil
	}
	ok, err := Ready(ctx, db, method, recipient, now)
	return err == nil && ok && w.forwardEpoch(method, recipient) == epoch, err
}

// Provider failure is local information, too. A successful observation from
// a different process cannot make this one ready through shared PG alone.
func (w *Worker) invalidateObservation(claims ...*claim) {
	w.observationMu.Lock()
	defer w.observationMu.Unlock()
	for _, c := range claims {
		if c == nil {
			clear(w.observedForward)
			return
		}
		delete(w.observedForward, [2]string{c.m, c.a})
	}
}

func (w *Worker) recordForward(c *claim, next string, commitErr error) {
	if c.lane != "forward" {
		return
	}
	if commitErr != nil || c.lo != c.cursor || c.lo >= c.hi ||
		(next != "" && c.page == 1<<63-1) {
		w.invalidateObservation(c)
		return
	}
	w.observationMu.Lock()
	defer w.observationMu.Unlock()
	now := time.Now()
	if !now.Before(w.pruneObservations) {
		for key, item := range w.observedForward {
			if now.Sub(item.readyAt) >= observationFreshness && now.Sub(item.prefixAt) >= observationFreshness {
				delete(w.observedForward, key)
			}
		}
		w.pruneObservations = now.Add(observationFreshness)
	}
	key := [2]string{c.m, c.a}
	item := w.observedForward[key]
	switch {
	case c.page == 0 && c.fp == "":
		// First page of a fresh window on this worker.
	case c.page > 0 && c.fp != "" && !item.prefixAt.IsZero() &&
		now.Sub(item.prefixAt) < observationFreshness &&
		item.lo == c.lo && item.hi == c.hi && item.page == c.page &&
		item.nextHash == sha256.Sum256([]byte(c.fp)):
		// Exact next page of our own acknowledged prefix.
	default:
		// Still preserve the durable cursor. A previous process's prefix or
		// a skipped page cannot establish this worker's current authority.
		if item.readyAt.IsZero() {
			delete(w.observedForward, key)
		} else {
			w.observedForward[key] = forwardObservation{epoch: item.epoch, readyAt: item.readyAt}
		}
		return
	}
	if w.observedForward == nil {
		w.observedForward = make(map[[2]string]forwardObservation)
	}
	if next == "" {
		// Healthy progress on an already-qualified watch is not a revocation.
		epoch := item.liveEpoch(now)
		if epoch == 0 {
			if w.lastEpoch == ^uint64(0) {
				delete(w.observedForward, key)
				return
			}
			w.lastEpoch++
			epoch = w.lastEpoch
		}
		w.observedForward[key] = forwardObservation{epoch: epoch, readyAt: now}
		return
	}
	w.observedForward[key] = forwardObservation{
		epoch: item.epoch, readyAt: item.readyAt, prefixAt: now, lo: c.lo, hi: c.hi,
		page: c.page + 1, nextHash: sha256.Sum256([]byte(next)),
	}
}

// RegisterWatch never moves existing progress or reassigns ownership. Call only
// after validating/recording the exclusive project owner in the same transaction.
func RegisterWatch(ctx context.Context, tx *sql.Tx, method, recipientHex string, h tron.Header) error {
	_, e := tx.ExecContext(ctx, `INSERT INTO huetix_m0.tron_scan_watch(method,recipient_hex,start_height,start_id,start_ms,frontier_ms,head_height,head_id,head_ms)
 VALUES($1,$2,$3,$4,$5,$5,$3,$4,$5) ON CONFLICT DO NOTHING`, method, recipientHex, h.Number, h.ID, h.TimeMS)
	if e != nil {
		return e
	}
	_, e = tx.ExecContext(ctx, `INSERT INTO huetix_m0.tron_scan_tracks(method,recipient_hex,lane,job_key,origin_ms,cursor_ms)
 SELECT method,recipient_hex,l,'',start_ms,start_ms FROM huetix_m0.tron_scan_watch CROSS JOIN (VALUES ('forward'),('overlap'),('audit')) x(l)
 WHERE method=$1 AND recipient_hex=$2 ON CONFLICT DO NOTHING`, method, recipientHex)
	return e
}

// RegisterOrderWindow is part of issuance, before sending the invoice. Expiry
// never drops its reconciliation work. No reset of an old obligation on retry.
func RegisterOrderWindow(ctx context.Context, tx *sql.Tx, m, a, trade string, created, expires int64) error {
	if trade == "" || expires-created != 1200000 || created <= 0 {
		return errors.New("invalid TRON order window")
	}
	createdWindow, e := tx.ExecContext(ctx, `INSERT INTO huetix_m0.tron_scan_tracks(method,recipient_hex,lane,job_key,origin_ms,until_ms,cursor_ms)
 VALUES ($1,$2,'invoice',$3,$4,$5,$4) ON CONFLICT DO NOTHING`, m, a, trade, created, expires)
	if e != nil {
		return e
	}
	n, e := createdWindow.RowsAffected()
	if e != nil {
		return e
	}
	if n == 1 {
		// Issuance holds this watch. Shorten a healthy idle wait without
		// touching a continuation, an error deadline or a provider hold.
		_, e = tx.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_tracks
 SET next_due=least(next_due,statement_timestamp()+interval '30 seconds')
 WHERE method=$1 AND recipient_hex=$2 AND lane='forward' AND page_lo IS NULL
 AND last_error='' AND attempts=0 AND next_due>statement_timestamp()+interval '30 seconds'`, m, a)
		return e
	}
	var same bool
	e = tx.QueryRowContext(ctx, `SELECT origin_ms=$4 AND until_ms=$5 FROM huetix_m0.tron_scan_tracks WHERE method=$1 AND recipient_hex=$2 AND lane='invoice' AND job_key=$3`, m, a, trade, created, expires).Scan(&same)
	if e == nil && !same {
		return errors.New("TRON obligation identity conflict")
	}
	return e
}

type Querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Ready is issuance-only; a false result must never deactivate recovery.
func Ready(ctx context.Context, db Querier, m, a string, now time.Time) (bool, error) {
	var ok bool
	e := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM huetix_m0.tron_scan_watch w WHERE method=$1 AND recipient_hex=$2 AND NOT held AND last_error=''
 AND checked_at BETWEEN $3::timestamptz-interval '90 seconds' AND $3::timestamptz+interval '5 seconds'
 AND EXISTS(SELECT FROM huetix_m0.tron_scan_health h WHERE NOT h.held AND h.last_error='' AND h.retry_at<=$3 AND h.checked_at BETWEEN $3::timestamptz-interval '90 seconds' AND $3::timestamptz+interval '5 seconds')
 AND head_ms BETWEEN floor(extract(epoch FROM $3::timestamptz)*1000)::bigint-120000 AND floor(extract(epoch FROM $3::timestamptz)*1000)::bigint+5000
 AND frontier_ms >= head_ms-90000 AND NOT EXISTS(SELECT FROM huetix_m0.tron_scan_tracks t WHERE (t.method,t.recipient_hex)=(w.method,w.recipient_hex)
 AND (t.last_error<>'' OR t.next_due < $3::timestamptz-interval '1 day'))
 AND NOT EXISTS(SELECT FROM huetix_m0.tron_receipt_jobs j WHERE(j.method,j.recipient_hex)=(w.method,w.recipient_hex) AND j.state='pending' AND (j.first_seen<$3::timestamptz-interval '90 seconds' OR j.last_error<>'')))`, m, a, now).Scan(&ok)
	return ok, e
}

type claim struct {
	m, a, key, lane, fp, tx, startID, headID                                          string
	gen, start, head, startMS, prevHeadMS, origin, cursor, until, cycle, lo, hi, page int64
	tries                                                                             int
	receipt                                                                           bool
}

var errStale = errors.New("TRON scanner lease superseded")

// One Step takes at most one page and one receipt, under separate persisted
// fences. One failure must not discard previously queued receipt work.
func (w *Worker) Step(ctx context.Context) (bool, error) {
	if w == nil || w.DB == nil || w.Source == nil {
		return false, errors.New("TRON scanner unconfigured")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	can, e := w.hasWork(ctx)
	if e != nil || !can {
		return false, e
	}
	h, e := w.boundary(ctx)
	if e != nil {
		w.invalidateObservation(nil)
		return false, e
	}
	did := false
	var errs []error
	for _, receipt := range []bool{false, true} {
		c, e := w.claim(ctx, h, receipt)
		if e != nil {
			errs = append(errs, e)
			continue
		}
		if c == nil {
			continue
		}
		did = true
		if h.Number < c.head || (h.Number == c.head && (h.ID != c.headID || h.TimeMS != c.prevHeadMS)) || h.TimeMS < c.prevHeadMS {
			if h.Number == c.head {
				e = w.hold(ctx, c, "solidified_head_conflict")
			} else {
				e = w.fail(ctx, c, "regressed_head", time.Minute, false)
			}
		} else if !receipt && c.hi > h.TimeMS-30000 {
			e = w.fail(ctx, c, "window_ahead_of_head", time.Minute, false)
		} else if receipt {
			e = w.processReceipt(ctx, c, h)
		} else {
			e = w.processPage(ctx, c, h)
		}
		if e != nil {
			errs = append(errs, e)
			var he *tron.HTTPError
			if errors.As(e, &he) && he.RetryDelay() > 0 {
				break
			}
		}
	}
	if !did && len(errs) == 0 {
		// A due window may still start beyond the solidified cutoff. Reuse
		// only this successfully committed boundary for a short time rather
		// than spending another request on every idle pass. Keep checking
		// due work against it, and never extend it past its observation time.
		if at := w.headObserved.Load(); at != nil {
			w.cacheUntil = at.Add(10 * time.Second)
		}
	}
	return did, errors.Join(errs...)
}

// Run is a bounded single executor. Independent starts are fenced in PG.
func (w *Worker) Run(ctx context.Context) {
	failures := 0
	for ctx.Err() == nil {
		did, e := w.Step(ctx)
		wait := 2 * time.Second
		if did {
			wait = 250 * time.Millisecond
		}
		if e != nil {
			failures++
			wait = backoff(failures, e)
		} else {
			failures = 0
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}
func backoff(attempt int, e error) time.Duration {
	d := time.Second * time.Duration(1<<min(max(1, attempt), 8))
	d += time.Duration(rand.Int64N(int64(d/4) + 1))
	var r interface{ RetryDelay() time.Duration }
	if errors.As(e, &r) {
		d = max(d, r.RetryDelay())
	}
	return min(d, 24*time.Hour)
}
func (w *Worker) claim(ctx context.Context, h tron.Header, receipt bool) (*claim, error) {
	t, e := w.DB.BeginTx(ctx, nil)
	if e != nil {
		return nil, e
	}
	defer t.Rollback()
	c := &claim{receipt: receipt}
	safe := h.TimeMS - 30000
	const wc = `w.start_height,w.start_id,w.start_ms,w.head_height,w.head_id,w.head_ms`
	// Serialize lease acquisition with provider holds, without keeping a
	// transaction open during HTTP. An elapsed deadline still fences any
	// local head read that started before it, even after a peer recovered.
	var admitted int
	e = t.QueryRowContext(ctx, `SELECT 1 FROM huetix_m0.tron_scan_health
 WHERE singleton AND NOT held AND retry_at<=clock_timestamp() AND retry_at<=$1
 AND last_error<>'provider_backoff' AND head_height<=$2 AND head_ms<=$3
 AND (head_height<>$2 OR head_id=$4) FOR SHARE`, w.cacheStarted, h.Number, h.TimeMS, h.ID).Scan(&admitted)
	if errors.Is(e, sql.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	if receipt {
		e = t.QueryRowContext(ctx, `SELECT j.method,j.recipient_hex,j.tx_id,j.attempts,`+wc+`
    FROM huetix_m0.tron_receipt_jobs j JOIN huetix_m0.tron_scan_watch w USING(method,recipient_hex)
    WHERE j.state='pending' AND NOT w.held AND w.lease_until<=clock_timestamp() AND j.next_due<=clock_timestamp()
    ORDER BY w.receipt_served,j.last_served,j.first_seen,j.method,j.recipient_hex,j.tx_id LIMIT 1 FOR UPDATE OF w,j SKIP LOCKED`).Scan(&c.m, &c.a, &c.tx, &c.tries, &c.start, &c.startID, &c.startMS, &c.head, &c.headID, &c.prevHeadMS)
	} else {
		// Keep watch order. Within a watch, give a due tip refresh room
		// before the 120 s issuance cutoff. Work already due at the last
		// forward commit vetoes the shortcut until it gets its turn.
		e = t.QueryRowContext(ctx, `SELECT t.method,t.recipient_hex,t.lane,t.job_key,t.origin_ms,t.cursor_ms,coalesce(t.until_ms,0),coalesce(t.cycle_hi,0),coalesce(t.page_lo,0),coalesce(t.page_hi,0),t.fingerprint,t.page_no,t.attempts,`+wc+`
    FROM huetix_m0.tron_scan_tracks t JOIN huetix_m0.tron_scan_watch w USING(method,recipient_hex)
    WHERE NOT w.held AND w.lease_until<=clock_timestamp() AND t.next_due<=clock_timestamp()
    AND (t.page_lo IS NOT NULL OR (CASE t.lane WHEN 'forward' THEN t.cursor_ms ELSE t.origin_ms END)<$1)
    ORDER BY w.page_served,
      CASE WHEN $2 AND t.lane='forward' AND t.page_lo IS NULL AND t.last_error='' AND t.attempts=0
            AND w.checked_at IS NOT NULL AND w.last_error='' AND $1-t.cursor_ms<=3600000
            AND w.head_ms<=floor(extract(epoch FROM statement_timestamp())*1000)::bigint-100000
            AND NOT EXISTS (SELECT FROM huetix_m0.tron_scan_tracks d
              WHERE d.method=w.method AND d.recipient_hex=w.recipient_hex
                AND d.lane<>'forward' AND d.next_due<=w.checked_at)
           THEN 0 ELSE 1 END,
      mod((CASE t.lane WHEN 'forward' THEN 0 WHEN 'overlap' THEN 1 WHEN 'invoice' THEN 2 ELSE 3 END)-w.last_lane+3,4),t.last_served,t.next_due,t.method,t.recipient_hex,t.lane,t.job_key LIMIT 1 FOR UPDATE OF w,t SKIP LOCKED`, safe, w.workspace).Scan(&c.m, &c.a, &c.lane, &c.key, &c.origin, &c.cursor, &c.until, &c.cycle, &c.lo, &c.hi, &c.fp, &c.page, &c.tries, &c.start, &c.startID, &c.startMS, &c.head, &c.headID, &c.prevHeadMS)
	}
	if errors.Is(e, sql.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	e = t.QueryRowContext(ctx, `UPDATE huetix_m0.tron_scan_watch SET generation=generation+1,
 page_served=CASE WHEN $3 THEN page_served ELSE clock_timestamp() END,
 receipt_served=CASE WHEN $3 THEN clock_timestamp() ELSE receipt_served END,
 last_lane=CASE $4 WHEN 'forward' THEN 0 WHEN 'overlap' THEN 1 WHEN 'invoice' THEN 2 WHEN 'audit' THEN 3 ELSE last_lane END,
 lease_until=clock_timestamp()+interval '45 seconds' WHERE method=$1 AND recipient_hex=$2 RETURNING generation`, c.m, c.a, receipt, c.lane).Scan(&c.gen)
	if e != nil {
		return nil, e
	}
	if receipt {
		_, e = t.ExecContext(ctx, `UPDATE huetix_m0.tron_receipt_jobs SET last_served=clock_timestamp() WHERE method=$1 AND recipient_hex=$2 AND tx_id=$3`, c.m, c.a, c.tx)
	} else {
		if c.lo == 0 {
			c.lo, c.hi = c.cursor, safe
			switch c.lane {
			case "overlap":
				c.lo = max(c.origin, safe-600000)
			case "invoice":
				c.lo = c.origin
				c.hi = min(c.until, safe)
			case "audit":
				if c.cycle == 0 {
					c.cycle = safe
				}
				c.hi = min(safe, c.cycle)
			}
			c.hi = min(c.hi, c.lo+3600000)
			if c.lo >= c.hi {
				return nil, fmt.Errorf("invalid TRON %s interval", c.lane)
			}
		}
		_, e = t.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_tracks SET last_served=clock_timestamp(),page_lo=$5,page_hi=$6,cycle_hi=NULLIF($7::bigint,0) WHERE method=$1 AND recipient_hex=$2 AND lane=$3 AND job_key=$4`, c.m, c.a, c.lane, c.key, c.lo, c.hi, c.cycle)
	}
	if e != nil {
		return nil, e
	}
	if e = t.Commit(); e != nil {
		return nil, e
	}
	return c, nil
}
func (w *Worker) transaction(ctx context.Context, c *claim, fn func(*sql.Tx) error) error {
	t, e := w.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer t.Rollback()
	var g int64
	e = t.QueryRowContext(ctx, `SELECT generation FROM huetix_m0.tron_scan_watch WHERE method=$1 AND recipient_hex=$2 FOR UPDATE`, c.m, c.a).Scan(&g)
	if e != nil {
		return e
	}
	if g != c.gen {
		return errStale
	}
	if e = fn(t); e != nil {
		return e
	}
	_, e = t.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_watch SET lease_until='-infinity' WHERE method=$1 AND recipient_hex=$2`, c.m, c.a)
	if e != nil {
		return e
	}
	return t.Commit()
}
func (w *Worker) hold(ctx context.Context, c *claim, reason string) error {
	w.invalidateObservation(c)
	return w.transaction(ctx, c, func(t *sql.Tx) error {
		_, e := t.ExecContext(ctx, `INSERT INTO huetix_m0.tron_scan_incidents(method,recipient_hex,tx_id,reason) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, c.m, c.a, c.tx, reason)
		if e != nil {
			return e
		}
		_, e = t.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_watch SET held=true,last_error=$3 WHERE method=$1 AND recipient_hex=$2`, c.m, c.a, reason)
		return e
	})
}
func (w *Worker) fail(ctx context.Context, c *claim, reason string, delay time.Duration, restart bool) error {
	return w.transaction(ctx, c, func(t *sql.Tx) error {
		if c.receipt {
			_, e := t.ExecContext(ctx, `UPDATE huetix_m0.tron_receipt_jobs SET attempts=least(attempts+1,1000),last_error=$4,next_due=clock_timestamp()+$5::bigint*interval '1 millisecond' WHERE method=$1 AND recipient_hex=$2 AND tx_id=$3`, c.m, c.a, c.tx, reason, delay.Milliseconds())
			return e
		}
		if restart {
			if _, e := t.ExecContext(ctx, `DELETE FROM huetix_m0.tron_scan_tokens WHERE method=$1 AND recipient_hex=$2 AND lane=$3 AND job_key=$4`, c.m, c.a, c.lane, c.key); e != nil {
				return e
			}
		}
		_, e := t.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_tracks SET attempts=least(attempts+1,1000),
  last_error=CASE WHEN lane='audit' AND last_error='fingerprint_cycle' AND $5 IN ('history_unavailable','expired_fingerprint') THEN last_error ELSE $5 END,
  next_due=clock_timestamp()+$6::bigint*interval '1 millisecond',fingerprint=CASE WHEN $7 THEN '' ELSE fingerprint END,page_no=CASE WHEN $7 THEN 0 ELSE page_no END
  WHERE method=$1 AND recipient_hex=$2 AND lane=$3 AND job_key=$4`, c.m, c.a, c.lane, c.key, reason, delay.Milliseconds(), restart)
		return e
	})
}
func (w *Worker) processPage(ctx context.Context, c *claim, h tron.Header) error {
	p, e := w.Source.HistoryPage(ctx, c.m, c.a, c.lo, c.hi, c.fp)
	if e != nil {
		if errors.Is(e, tron.ErrConflict) {
			return w.hold(ctx, c, "page_source_conflict")
		}
		w.invalidateObservation(c)
		if c.fp != "" {
			switch {
			case errors.Is(e, tron.ErrFingerprintExpired):
				return w.sourceFailure(ctx, c, "expired_fingerprint", e, true)
			case errors.Is(e, tron.ErrFingerprintCycle):
				return w.sourceFailure(ctx, c, "fingerprint_cycle", e, true)
			}
		}
		return w.sourceFailure(ctx, c, "history_unavailable", e, false)
	}
	if len(p.TxIDs) > 200 || len(p.Next) > 4096 {
		w.invalidateObservation(c)
		return w.fail(ctx, c, "invalid_history", backoff(c.tries+1, nil), false)
	}
	e = w.transaction(ctx, c, func(t *sql.Tx) error {
		if p.Next != "" {
			digest := sha256.Sum256([]byte(p.Next))
			r, e := t.ExecContext(ctx, `INSERT INTO huetix_m0.tron_scan_tokens(method,recipient_hex,lane,job_key,token_hash) VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, c.m, c.a, c.lane, c.key, digest[:])
			if e != nil {
				return e
			}
			n, e := r.RowsAffected()
			if e != nil {
				return e
			}
			if n == 0 {
				return errCycle
			}
		}
		if len(p.TxIDs) > 0 {
			// Merge exact observed ranges, not their convex hull: never cover an
			// unqueried gap between disjoint invoice/audit windows. A pending receipt
			// discovered by two pages keeps both ranges even before it is available.
			_, e := t.ExecContext(ctx, `INSERT INTO huetix_m0.tron_receipt_jobs AS j(method,recipient_hex,tx_id,windows) SELECT $1,$2,d.tx_id,int8multirange(int8range($4,$5,'[)'))
       FROM (SELECT tx_id,min(ord) AS first_occurrence FROM unnest($3::text[])
         WITH ORDINALITY AS page_ids(tx_id,ord) GROUP BY tx_id) d
       ORDER BY d.first_occurrence
   ON CONFLICT(method,recipient_hex,tx_id) DO UPDATE SET windows=j.windows+excluded.windows,
   state=CASE WHEN j.state='outside' AND excluded.windows @> j.check_time_ms THEN 'pending'
    WHEN $6='audit' AND j.state IN ('ignored','verified','boundary','outside') AND j.checked_at < clock_timestamp()-interval '20 hours' THEN 'pending' ELSE j.state END,
   next_due=CASE WHEN j.state<>'pending' THEN '-infinity'::timestamptz ELSE j.next_due END`, c.m, c.a, p.TxIDs, c.lo, c.hi, c.lane)
			if e != nil {
				return e
			}
		}
		if p.Next != "" {
			// Keep a known audit cycle visible during replay. The terminal
			// page clears it; an ordinary forward prefix keeps its old policy.
			_, e := t.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_tracks SET fingerprint=$5,page_no=page_no+1,
   last_error=CASE WHEN lane='audit' AND last_error='fingerprint_cycle' THEN last_error ELSE '' END,attempts=0,next_due=clock_timestamp()
   WHERE method=$1 AND recipient_hex=$2 AND lane=$3 AND job_key=$4`, c.m, c.a, c.lane, c.key, p.Next)
			return e
		}
		_, e := t.ExecContext(ctx, `DELETE FROM huetix_m0.tron_scan_tokens WHERE method=$1 AND recipient_hex=$2 AND lane=$3 AND job_key=$4`, c.m, c.a, c.lane, c.key)
		if e != nil {
			return e
		}
		cursor := c.origin
		delay := time.Duration(0)
		cycle := int64(0)
		switch c.lane {
		case "forward":
			cursor = c.hi
			if cursor >= h.TimeMS-30000 {
				delay, e = w.nextForward(ctx, t, c, h)
				if e != nil {
					return e
				}
			}
			_, e = t.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_watch SET frontier_ms=greatest(frontier_ms,$3),head_height=$4,head_id=$5,head_ms=$6,checked_at=clock_timestamp(),last_error='' WHERE method=$1 AND recipient_hex=$2`, c.m, c.a, c.hi, h.Number, h.ID, h.TimeMS)
			if e != nil {
				return e
			}
		case "overlap", "invoice":
			delay = w.recheckDelay(time.Now(), c, h)
		case "audit":
			if c.hi < c.cycle {
				cursor = c.hi
				cycle = c.cycle
				if w.workspace && c.hi-c.origin >= 86400000 {
					// Pace long historical audits after the first day. The
					// separate forward catch-up and receipt queues stay due.
					delay = alignedRecheck(time.Now(), 8*time.Minute)
				}
			} else {
				delay = 24 * time.Hour
			}
		}
		_, e = t.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_tracks SET page_lo=NULL,page_hi=NULL,page_no=0,fingerprint='',cursor_ms=$5,cycle_hi=NULLIF($6::bigint,0),attempts=0,last_error='',last_completed=CASE WHEN lane='audit' AND $6::bigint<>0 THEN last_completed ELSE clock_timestamp() END,next_due=clock_timestamp()+$7::bigint*interval '1 millisecond' WHERE method=$1 AND recipient_hex=$2 AND lane=$3 AND job_key=$4`, c.m, c.a, c.lane, c.key, cursor, cycle, delay.Milliseconds())
		return e
	})
	if errors.Is(e, errCycle) {
		w.invalidateObservation(c)
		return w.fail(ctx, c, "fingerprint_cycle", backoff(c.tries+1, nil), true)
	}
	// Retain authority only after a known commit of a complete current-source
	// window. A committed continuation may extend only our own exact prefix.
	w.recordForward(c, p.Next, e)
	return e
}

var errCycle = errors.New("TRON continuation cycle")
