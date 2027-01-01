package bnbstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
)

// ErrFrontierProbePending means a committed native probe ticket has no
// conclusive local finish. A restart or another worker may not assume it was benign.
var ErrFrontierProbePending = errors.New("native BNB frontier probe unresolved")

// FrontierProbe is a single attempt capability. It is never loaded from SQL
// by a successor worker, exposed over HTTP, or supplied by a merchant.
type FrontierProbe struct {
	ticket string
	anchor bnbsource.Anchor
	stamp  uint64
	watch  int64
}

func (p FrontierProbe) matches(c cursor) bool {
	return p.ticket != "" && c.anchor == p.anchor && c.blockTime == p.stamp && c.generation == p.watch
}

// ArmFrontierProbe commits before a remote read that can reveal a qualified
// contradiction. Settlement shares the singleton row lock with this write.
// The lock is never held over RPC. No membership or coverage can change
// while this ticket is checking, so its exact cohort cannot drift.
func (s Store) ArmFrontierProbe(ctx context.Context, snap Snapshot) (FrontierProbe, error) {
	return s.armFrontierProbe(ctx, snap, s.changeProbe)
}

func (s Store) armFrontierProbe(ctx context.Context, snap Snapshot, transition probeTransition) (FrontierProbe, error) {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return FrontierProbe{}, fmt.Errorf("%w: create native probe ticket", ErrUnavailable)
	}
	p := FrontierProbe{hex.EncodeToString(bytes[:]), snap.Anchor, snap.BlockTime, snap.Generation}
	if s.DB == nil || !validAnchor(snap.Anchor) || !validQuantity(snap.BlockTime) || snap.Generation < 1 {
		return FrontierProbe{}, ErrInvalid
	}
	err := transition(ctx, p, func(c cursor) bool {
		return c.probeChecking && c.probeTicket.String == p.ticket && !c.heldHash.Valid
	}, func(tx *sql.Tx, c cursor) error {
		if c.heldHash.Valid {
			return ErrFrontierHeld
		}
		if c.probeChecking {
			return ErrFrontierProbePending
		}
		_, err := tx.ExecContext(ctx, `UPDATE huetix_m0.bnb_scan_state
		  SET probe_ticket=$1,probe_checking=true,accepted_height=NULL,accepted_hash=NULL,accepted_time=NULL WHERE singleton`, p.ticket)
		return err
	})
	if err != nil {
		return FrontierProbe{}, err
	}
	return p, nil
}

// FinishFrontierProbe closes an inconclusive check without authorizing
// issuance, or records a contradictory opaque same-height boundary. Use
// AcceptFrontierProbe only for a classified fresh non-contradictory head.
func (s Store) FinishFrontierProbe(ctx context.Context, p FrontierProbe, contradiction *bnbsource.Boundary) error {
	var exact string
	if contradiction != nil {
		h := contradiction.Head()
		if !validAnchor(h.Anchor()) || !validQuantity(h.Timestamp) || h.Height != p.anchor.Height || h.Hash == p.anchor.Hash {
			return ErrInvalid
		}
		exact = h.Hash
	}
	return s.completeFrontierProbe(ctx, p, exact, bnbsource.Header{})
}

// AcceptFrontierProbe binds authorization to this ticket and exact checked
// head. Publishing this result does not itself certify coverage or a watch.
func (s Store) AcceptFrontierProbe(ctx context.Context, p FrontierProbe, proof bnbsource.Boundary) error {
	h := proof.Head()
	if !validAnchor(h.Anchor()) || !validQuantity(h.Timestamp) || h.Height < p.anchor.Height ||
		(h.Height == p.anchor.Height && (h.Hash != p.anchor.Hash || h.Timestamp != p.stamp)) {
		return ErrInvalid
	}
	return s.completeFrontierProbe(ctx, p, "", h)
}

func (s Store) completeFrontierProbe(ctx context.Context, p FrontierProbe, exact string, proved bnbsource.Header) error {
	if s.DB == nil || p.ticket == "" {
		return ErrInvalid
	}
	var height, hash, stamp, heldHash any
	if exact != "" {
		heldHash = exact
	}
	if proved.Height > 0 {
		height, hash, stamp = proved.Height, proved.Hash, proved.Timestamp
	}
	return s.changeProbe(ctx, p, func(c cursor) bool {
		if c.probeChecking || c.probeTicket.String != p.ticket || c.heldHash.String != exact {
			return false
		}
		if proved.Height == 0 {
			return !c.acceptedHeight.Valid && !c.acceptedHash.Valid && !c.acceptedTime.Valid
		}
		return c.acceptedHeight.Int64 == int64(proved.Height) && c.acceptedHash.String == proved.Hash &&
			c.acceptedTime.Int64 == int64(proved.Timestamp)
	}, func(tx *sql.Tx, c cursor) error {
		if c.probeTicket.String != p.ticket || !c.probeChecking || c.heldHash.Valid {
			return ErrStale
		}
		_, err := tx.ExecContext(ctx, `UPDATE huetix_m0.bnb_scan_state
		  SET probe_checking=false,held_hash=$1,accepted_height=$2,accepted_hash=$3,accepted_time=$4 WHERE singleton`,
			heldHash, height, hash, stamp)
		return err
	})
}

// probeTransition permits an offline fixture to exercise the same SQL CAS on
// a specifically enrolled session. Stock callers still use changeProbe.
type probeTransition func(context.Context, FrontierProbe, func(cursor) bool, func(*sql.Tx, cursor) error) error

// After an ambiguous commit discard the connection, then lock and read back
// the exact ticket AND result. A missing result is not success: replay only
// that same transition under its still-armed ticket. If budget expires, the
// previously committed checking row remains fail-closed. No calls out.
func (s Store) changeProbe(ctx context.Context, p FrontierProbe, done func(cursor) bool, change func(*sql.Tx, cursor) error) error {
	var unknown error
	for attempt := 0; attempt < 2; attempt++ {
		committed, err := s.tryProbe(ctx, p, done, change)
		if !committed {
			if unknown != nil && err != nil {
				return errors.Join(ErrCommitUnknown, unknown, err)
			}
			return err
		}
		unknown = err
	}
	// The last COMMIT may itself have succeeded. Separate read-only result;
	// don't start a third COMMIT or bump the ticket under ambiguity.
	var c cursor
	err := scanCursor(s.DB.QueryRowContext(ctx, cursorSelect), &c)
	if err == nil && p.matches(c) && done(c) {
		return nil
	}
	return errors.Join(ErrCommitUnknown, unknown, err)
}

// A true first return denotes a COMMIT failure with unknown effect.
func (s Store) tryProbe(ctx context.Context, p FrontierProbe, done func(cursor) bool, change func(*sql.Tx, cursor) error) (bool, error) {
	conn, err := s.DB.Conn(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	c, err := readCursor(ctx, tx, true)
	if err != nil {
		return false, err
	}
	changed, err := applyLockedProbe(ctx, tx, c, p, done, change)
	if err != nil || !changed {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return true, err
	}
	return false, nil
}

// applyLockedProbe requires c to have been read with FOR UPDATE on tx.
// It never chooses a connection, retries, or decides a COMMIT outcome.
func applyLockedProbe(ctx context.Context, tx *sql.Tx, c cursor, p FrontierProbe, done func(cursor) bool, change func(*sql.Tx, cursor) error) (bool, error) {
	if !p.matches(c) {
		return false, ErrStale
	}
	if done(c) {
		return false, nil
	}
	if err := change(tx, c); err != nil {
		return false, err
	}
	return true, nil
}
