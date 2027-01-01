package gateway

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

const (
	usdcReadyProofTTL = 20 * time.Second
	usdcReadyProofCap = 4096
)

var (
	usdcReadyAddress = regexp.MustCompile("^0x[0-9a-f]{40}$")
	// The range ended on an incident already committed for a specific USDC
	// watch. It must not be mistaken for lane-wide provider failure.
	errUSDCDurableHold = fmt.Errorf("%w: scoped USDC watch held", scanner.ErrFinality)
)

type usdcReadyProof struct {
	checkpoint scanner.Header
	at         time.Time
}

type usdcReadyView struct {
	generation uint64
	head       scanner.Header
	at         time.Time
	proof      map[string]usdcReadyProof
}

func (w *USDCObservationWorker) clearReadyView() {
	w.readyMu.Lock()
	defer w.readyMu.Unlock()
	w.readyView = usdcReadyView{generation: w.readyView.generation + 1}
}

func (w *USDCObservationWorker) updateReadyView(head scanner.Header, cs []scanner.Cursor, end scanner.Header) {
	w.readyMu.Lock()
	defer w.readyMu.Unlock()
	now := time.Now()
	if w.readyView.proof == nil {
		w.readyView.proof = make(map[string]usdcReadyProof, len(cs))
	}
	w.readyView.head, w.readyView.at = head, now
	for address, p := range w.readyView.proof {
		if now.Sub(p.at) > usdcReadyProofTTL {
			delete(w.readyView.proof, address)
		}
	}
	for _, c := range cs {
		if end.Height == 0 {
			delete(w.readyView.proof, c.Recipient)
		} else if _, exists := w.readyView.proof[c.Recipient]; exists || len(w.readyView.proof) < usdcReadyProofCap {
			w.readyView.proof[c.Recipient] = usdcReadyProof{checkpoint: end, at: now}
		}
	}
}

func (w *USDCObservationWorker) readyProof(address string) (usdcReadyProof, bool) {
	p, _, ok := w.readIssueProof(address)
	return p, ok
}

func (w *USDCObservationWorker) readIssueProof(address string) (usdcReadyProof, uint64, bool) {
	w.readyMu.RLock()
	defer w.readyMu.RUnlock()
	p, ok := w.readyProofLocked(address)
	return p, w.readyView.generation, ok
}

// holdIssueProof is called only after the durable allocation scope is locked.
// Step never holds a database lock while publishing readiness, so this local
// read lease cannot invert watcher/issuer database locks. Never call RPC or SQL
// with this lease held, except for the allocation's existing bounded Commit.
func (w *USDCObservationWorker) holdIssueProof(address string, generation uint64, checkpoint scanner.Header) func() {
	w.readyMu.RLock()
	p, ok := w.readyProofLocked(address)
	if !ok || w.readyView.generation != generation || p.checkpoint != checkpoint {
		w.readyMu.RUnlock()
		return nil
	}
	return w.readyMu.RUnlock
}

func (w *USDCObservationWorker) readyProofLocked(address string) (usdcReadyProof, bool) {
	view := w.readyView
	p, ok := view.proof[address]
	now := time.Now()
	h := p.checkpoint
	headAge := now.Sub(time.Unix(int64(view.head.Time), 0))
	return p, ok && now.Sub(view.at) <= usdcReadyProofTTL && now.Sub(p.at) <= usdcReadyProofTTL &&
		headAge >= -10*time.Second && headAge <= time.Minute &&
		h.Height <= view.head.Height && view.head.Height-h.Height <= w.readyMaxLag &&
		(h.Height != view.head.Height || h.Hash == view.head.Hash && h.Time == view.head.Time)
}

// Ready governs issuing new invoices only. It needs a fresh, scoped
// observation from this worker and a PostgreSQL reread of the exact checked
// anchor, active authorized address and current callback opt-in. Restart
// never inherits a process-local proof of freshness; a fresh verification
// of the same durable checkpoint can establish readiness without moving it.
// No RPC or registration happens here.
func (w *USDCObservationWorker) Ready(ctx context.Context, address string) (bool, error) {
	if w == nil || w.source == nil || !usdcReadyAddress.MatchString(address) {
		return false, nil
	}
	if ctx == nil {
		return false, scanner.ErrCursor
	}
	p, ok := w.readyProof(address)
	if !ok {
		return false, nil
	}
	h := p.checkpoint
	var valid bool
	err := w.store.DB.QueryRowContext(ctx, `SELECT EXISTS(
	 SELECT FROM huetix_m0.usdc_scan_cursors w JOIN huetix_m0.projects p ON p.id=w.project_id
	 JOIN huetix_m0.callback_versions c ON (c.project_id,c.version)=(p.id,p.callback_version)
	 WHERE w.recipient=$1 AND p.current_address=w.recipient AND c.bsc_usdc_profile=$2
	 AND w.checked AND NOT w.incident AND (w.height,w.block_hash,w.block_time)=($3,$4,$5))`,
		address, usdcstore.CallbackProfile, h.Height, h.Hash, h.Time).Scan(&valid)
	if err != nil || !valid {
		return false, err
	}
	// A concurrently failed or refreshed source cannot reuse a prior
	// attestation while the PostgreSQL check was in flight. The issuer
	// still rechecks the durable incident/profile under its own lock.
	now, ok := w.readyProof(address)
	return ok && now == p, nil
}

// holdUSDCCheckpoint is one existing-schema transaction. Like settlement, it
// obtains the watch lock before the staged inbox rows. The old cursor/evidence
// and prior Paid/effect/outbox records stay intact. Call only after a previously
// admitted source double-checks the contradictory numbered finalized header.
func holdUSDCCheckpoint(ctx context.Context, db *sql.DB, cs []scanner.Cursor, observed scanner.Header) error {
	if len(cs) == 0 || observed.Height != cs[0].Height || observed.Hash == cs[0].Hash {
		return scanner.ErrInvalid
	}
	for _, c := range cs {
		if c.Height != cs[0].Height || c.Hash != cs[0].Hash {
			return scanner.ErrCursor
		}
	}
	cxn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer cxn.Close()
	tx, err := cxn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ordered := slices.Clone(cs)
	slices.SortFunc(ordered, func(a, b scanner.Cursor) int { return strings.Compare(a.Recipient, b.Recipient) })
	for _, c := range ordered {
		var locked string
		err = tx.QueryRowContext(ctx, `SELECT recipient FROM huetix_m0.usdc_scan_cursors
		 WHERE (recipient,height,block_hash)=($1,$2,$3) AND NOT incident FOR UPDATE`, c.Recipient, c.Height, c.Hash).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			return scanner.ErrStale
		}
		if err != nil {
			return err
		}
	}
	for _, c := range ordered {
		if _, err = tx.ExecContext(ctx, `UPDATE huetix_m0.usdc_inbox SET incident=true
		 WHERE recipient=$1 AND block_height<=$2 AND contract=$3 AND NOT incident`, c.Recipient, c.Height, usdcstore.Contract); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.usdc_scan_incidents(recipient,cursor_height,kind)
		 VALUES($1,$2,'finalized_header_changed') ON CONFLICT DO NOTHING`, c.Recipient, c.Height); err != nil {
			return err
		}
		changed, err := tx.ExecContext(ctx, `UPDATE huetix_m0.usdc_scan_cursors SET incident=true
		 WHERE (recipient,height,block_hash)=($1,$2,$3) AND NOT incident`, c.Recipient, c.Height, c.Hash)
		if err != nil {
			return err
		}
		n, err := changed.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return scanner.ErrStale
		}
	}
	if err := tx.Commit(); err != nil {
		_ = cxn.Raw(func(any) error { return driver.ErrBadConn })
		return fmt.Errorf("%w: %w", usdcstore.ErrUnknownCommit, err)
	}
	return errUSDCDurableHold
}
