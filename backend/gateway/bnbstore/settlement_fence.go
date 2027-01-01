package bnbstore

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
)

// ErrSettlementHeld is retryable only after separately reviewed recovery.
// A held but unprocessed observation is retained without a disposition.
var ErrSettlementHeld = errors.New("native BNB settlement scope is held")

// HeldAt is initially NULL on registration. Shared locks allow independent
// readers; the transaction installing a hold takes the exclusive row lock.
// Use the same lock before checking or writing money, never a prior SELECT.
func lockNativeFence(ctx context.Context, tx *sql.Tx, project, recipient string, write bool) (bool, error) {
	q := `SELECT held_at FROM huetix_m0.bnb_settlement_fences WHERE (project_id,recipient)=($1,$2)`
	if write {
		q += " FOR NO KEY UPDATE"
	} else {
		q += " FOR SHARE"
	}
	var at sql.NullTime
	if err := tx.QueryRowContext(ctx, q, project, recipient).Scan(&at); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, ErrUnknownWatch
		}
		return false, err
	}
	return at.Valid, nil
}

// FinalizeFrontierHold expands an already committed exact contradiction to
// its frozen enrolled cohort. It never consults a new head or accepts a
// caller-supplied hash. Consumer is already closed by held_hash, even if
// this expansion times out waiting for an independent scoped writer.
func (r IssuanceReadiness) FinalizeFrontierHold(ctx context.Context, expected Snapshot) error {
	if r.DB == nil || !expected.Held || !validAnchor(expected.Anchor) || !validQuantity(expected.BlockTime) {
		return ErrInvalid
	}
	if expected.Generation < 1 ||
		expected.Generation != int64(len(expected.Watches)) {
		return ErrStale
	}
	tx, err := r.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return ErrUnavailable
	}
	defer tx.Rollback()
	for i, w := range expected.Watches {
		if !validWatch(w, expected.Anchor) || (i > 0 && expected.Watches[i-1].Recipient >= w.Recipient) {
			return ErrStale
		}
		if _, err := lockNativeFence(ctx, tx, w.ProjectID, w.Recipient, true); err != nil {
			return err
		}
	}
	cur, err := readCursor(ctx, tx, true)
	if err != nil {
		return err
	}
	if cur.anchor != expected.Anchor || cur.blockTime != expected.BlockTime || cur.generation != expected.Generation {
		return ErrStale
	}
	watches, err := readWatches(ctx, tx, cur)
	if err != nil {
		return err
	}
	if !slices.Equal(watches, expected.Watches) {
		return ErrStale
	}
	if !cur.heldHash.Valid || cur.probeChecking {
		return ErrStale
	}
	if cur.holdScoped {
		return nil
	}
	var heldAt time.Time
	if err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&heldAt); err != nil {
		return ErrUnavailable
	}
	for _, w := range watches {
		if err := holdNativeWatch(ctx, tx, w.ProjectID, w.Recipient, heldAt); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE huetix_m0.bnb_scan_state SET hold_scoped=true WHERE singleton`); err != nil {
		return ErrUnavailable
	}
	if tx.Commit() != nil {
		return ErrCommitUnknown
	}
	return nil
}

// Caller owns the exclusive native fence for this scope. Both stores change
// in one transaction; a certificate writer alone never admits settlement.
func holdNativeWatch(ctx context.Context, tx *sql.Tx, project, recipient string, at time.Time) error {
	if _, err := tx.ExecContext(ctx, `UPDATE huetix_m0.bnb_settlement_fences SET held_at=$3
	  WHERE (project_id,recipient)=($1,$2) AND held_at IS NULL`, project, recipient, at); err != nil {
		return ErrUnavailable
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO huetix_m0.bnb_issuance_readiness AS r(project_id,recipient,state,checked_at)
	  VALUES($1,$2,'held',$3)
	  ON CONFLICT(project_id,recipient) DO UPDATE SET state='held',height=NULL,block_hash=NULL,
	    block_time=NULL,watch_generation=NULL,probe_ticket=NULL,checked_at=excluded.checked_at WHERE r.state<>'held'`,
		project, recipient, at)
	if err != nil {
		return ErrUnavailable
	}
	return nil
}
