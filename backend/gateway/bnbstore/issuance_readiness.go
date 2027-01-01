package bnbstore

import (
	"context"
	"database/sql"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

// IssuanceReadiness records the receiving boundary for a project address.
// The observation worker records readiness and failures. This is an internal
// writer, and the issuer cannot generate readiness evidence on its own.
type IssuanceReadiness struct{ DB *sql.DB }

func (r IssuanceReadiness) Certify(ctx context.Context, project, recipient string, finalized bnbsource.Boundary, p FrontierProbe) error {
	return r.certify(ctx, project, recipient, finalized, p, 60)
}

// CertifyGross binds the exact current-state code proof to the accepted
// finalized ticket. The process rechecks live evidence before publishing it.
func (r IssuanceReadiness) CertifyGross(ctx context.Context, project, recipient string, finalized bnbsource.Boundary, p FrontierProbe,
	src *bnbsource.Client, evidence bnbsource.RecipientEvidence) error {
	if evidence.Head() != finalized.Head() || !evidence.ValidFor(src, recipient) {
		return orderstore.ErrPaymentNotReady
	}
	return r.certify(ctx, project, recipient, finalized, p, int64(GrossProofLifetime/time.Second))
}

func (r IssuanceReadiness) certify(ctx context.Context, project, recipient string, finalized bnbsource.Boundary, p FrontierProbe, ttl int64) error {
	h := finalized.Head()
	if r.DB == nil || !validProject(project) || !validRecipient(recipient) || p.ticket == "" ||
		!validAnchor(h.Anchor()) || !validQuantity(h.Timestamp) {
		return orderstore.ErrInvalid
	}
	result, err := r.DB.ExecContext(ctx, `INSERT INTO huetix_m0.bnb_issuance_readiness AS r
	 (project_id,recipient,state,height,block_hash,block_time,watch_generation,probe_ticket,checked_at)
	 SELECT w.project_id,w.recipient,'ready',s.height,s.block_hash,s.block_time,s.watch_generation,s.probe_ticket,clock_timestamp()
	 FROM huetix_m0.bnb_watch w JOIN huetix_m0.bnb_scan_state s ON s.singleton
	 WHERE (w.project_id,w.recipient)=($1,$2) AND (s.height,s.block_hash,s.block_time)=($3,$4,$5)
	  AND s.held_hash IS NULL AND NOT s.probe_checking AND s.height>=w.start_height AND s.last_generation=s.watch_generation
	  AND (s.probe_ticket,s.watch_generation)=($6,$7)
	  AND (s.accepted_height,s.accepted_hash,s.accepted_time)=(s.height,s.block_hash,s.block_time)
	  AND s.block_time BETWEEN extract(epoch FROM clock_timestamp())-$8 AND extract(epoch FROM clock_timestamp())
	 FOR SHARE OF s
	 ON CONFLICT(project_id,recipient) DO UPDATE SET state=excluded.state,height=excluded.height,
	  block_hash=excluded.block_hash,block_time=excluded.block_time,watch_generation=excluded.watch_generation,probe_ticket=excluded.probe_ticket,checked_at=excluded.checked_at
	 WHERE r.state<>'held'`, project, recipient, h.Height, h.Hash, h.Timestamp, p.ticket, p.watch, ttl)
	if err != nil {
		return orderstore.ErrUnavailable
	}
	n, err := result.RowsAffected()
	if err != nil {
		return orderstore.ErrUnavailable
	}
	if n != 1 {
		return orderstore.ErrPaymentNotReady
	}
	return nil
}

// Unavailable closes new issuance for this watch until a fresh certification.
// Hold is sticky: no ordinary pass/restart or merchant operation can reopen it.
// Existing obligations, evidence, and delivery are never altered here.

// Hold is called only by a trusted source writer after a positive scoped contradiction.
func (r IssuanceReadiness) Hold(ctx context.Context, project, recipient string) error {
	if r.DB == nil || !validProject(project) || !validRecipient(recipient) {
		return orderstore.ErrInvalid
	}
	tx, err := r.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return ErrUnavailable
	}
	defer tx.Rollback()
	if _, err = lockNativeFence(ctx, tx, project, recipient, true); err != nil {
		return err
	}
	var heldAt time.Time
	if err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&heldAt); err != nil {
		return ErrUnavailable
	}
	if err = holdNativeWatch(ctx, tx, project, recipient, heldAt); err != nil {
		return err
	}
	if tx.Commit() != nil {
		return ErrCommitUnknown
	}
	return nil
}

// Unavailable closes new issuance without quarantining admitted receipts.
func (r IssuanceReadiness) Unavailable(ctx context.Context, project, recipient string) error {
	if r.DB == nil || !validProject(project) || !validRecipient(recipient) {
		return orderstore.ErrInvalid
	}
	res, err := r.DB.ExecContext(ctx, `INSERT INTO huetix_m0.bnb_issuance_readiness AS r(project_id,recipient,state,checked_at)
	 SELECT project_id,recipient,'unavailable',clock_timestamp() FROM huetix_m0.bnb_watch WHERE (project_id,recipient)=($1,$2)
	 ON CONFLICT(project_id,recipient) DO UPDATE SET state=CASE WHEN r.state='held' THEN 'held' ELSE excluded.state END,
	  height=NULL,block_hash=NULL,block_time=NULL,watch_generation=NULL,probe_ticket=NULL,checked_at=excluded.checked_at`, project, recipient)
	if err != nil {
		return orderstore.ErrUnavailable
	}
	n, err := res.RowsAffected()
	if err != nil {
		return orderstore.ErrUnavailable
	}
	if n != 1 {
		return ErrUnknownWatch
	}
	return nil
}
