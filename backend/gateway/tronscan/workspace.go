package tronscan

import (
	"context"
	"database/sql"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/tron"
)

// Keep both asset histories near the same solidified-head read even after
// their page counts or retry schedules diverge. A fresh read still has to
// qualify each watch separately.
const (
	idlePeriod = 48 * time.Second
	activePoll = 30 * time.Second
)

func NewWorkspaceWorker(db *sql.DB, src Source) *Worker {
	return &Worker{DB: db, Source: src, workspace: true, forwardPoll: activePoll}
}

// Called only under the watch lock after finishing a forward window at the
// safe boundary. Use that boundary, not wall time, to leave the active lane.
func (w *Worker) nextForward(ctx context.Context, tx *sql.Tx, c *claim, h tron.Header) (time.Duration, error) {
	if !w.workspace {
		return w.forwardDelay(), nil
	}
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_m0.tron_scan_tracks
 WHERE method=$1 AND recipient_hex=$2 AND lane='invoice' AND until_ms>$3)`, c.m, c.a, c.hi).Scan(&active)
	observed := w.headObserved.Load()
	if err != nil || active || observed == nil {
		return activePoll, err
	}
	return idleDelay(time.Now(), *observed, time.UnixMilli(h.TimeMS)), nil
}

func idleDelay(now, observed, head time.Time) time.Duration {
	next := now.Truncate(idlePeriod).Add(idlePeriod)
	// The shared observation expires for diagnostics after 60 s, and
	// issuance requires a head no older than 120 s. Budget for queue and
	// network time from the original evidence, even on a cache hit.
	remaining := min(observed.Add(50*time.Second).Sub(now), head.Add(106*time.Second).Sub(now))
	return max(activePoll, min(next.Sub(now), remaining))
}

func alignedRecheck(now time.Time, period time.Duration) time.Duration {
	return now.Add(period).Round(idlePeriod).Sub(now)
}

func (w *Worker) recheckDelay(now time.Time, c *claim, h tron.Header) time.Duration {
	delay := 5 * time.Minute
	if c.lane == "invoice" {
		age := h.TimeMS - c.until
		if age >= 86400000 {
			return 24 * time.Hour
		}
		if w.workspace && age >= 3600000 {
			delay = 30 * time.Minute
		}
	}
	if w.workspace {
		return alignedRecheck(now, delay)
	}
	return delay
}
