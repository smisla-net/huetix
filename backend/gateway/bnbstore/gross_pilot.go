package bnbstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"math"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
)

// GrossProofLifetime matches the verified current-state source proof. It
// is measured from the pinned finalized block, not a recent access time.
const GrossProofLifetime = 20 * time.Second

type GrossIssueKey struct {
	Project, Recipient, Hash, Ticket string
	Height, BlockTime, Generation    int64
}

func (p FrontierProbe) GrossIssueKey(h bnbsource.Header, project, recipient string) GrossIssueKey {
	return GrossIssueKey{Project: project, Recipient: recipient, Hash: h.Hash, Ticket: p.ticket,
		Height: int64(h.Height), BlockTime: int64(h.Timestamp), Generation: p.watch}
}

type GrossPilot struct {
	WorkspaceGeneration                                      int64 // zero keeps the standalone Installed admission path
	Project, Recipient, Destination, KeyDigest, SourceDigest string
	CallbackVersion                                          int64
	USDCSuccessorCallbackVersion                             int64
}

// Validate only checks the private binding's shape. A pinned receiver,
// current address, already installed legacy watch and provider evidence
// are checked separately by the actual admission transaction.
func (p GrossPilot) Validate() bool {
	return validProject(p.Project) && validRecipient(p.Recipient) &&
		p.CallbackVersion > 0 && p.WorkspaceGeneration >= 0 &&
		(p.WorkspaceGeneration == 0 || p.USDCSuccessorCallbackVersion == 0) &&
		(p.USDCSuccessorCallbackVersion == 0 || p.USDCSuccessorCallbackVersion > p.CallbackVersion) &&
		hexDigits(p.KeyDigest, 64) && hexDigits(p.SourceDigest, 64) &&
		qualifiedNativeCallback(p.Destination, "0000000000000000")
}

// GrossPilotState distinguishes an admitted binding from fresh enrollment.
// Standalone admission requires a virgin BNB frontier. Workspace may enroll a
// new project on a shared frontier while keeping its existing obligations.
func (s Store) GrossPilotState(ctx context.Context, p GrossPilot) (bool, error) {
	if s.DB == nil || !p.Validate() {
		return false, ErrInvalid
	}
	return grossPilotState(ctx, s.DB, p)
}

func grossPilotState(ctx context.Context, q nativeQueryer, p GrossPilot) (bool, error) {
	if p.WorkspaceGeneration > 0 {
		return workspaceGrossPilotState(ctx, q, p)
	}
	var match, virgin bool
	err := q.QueryRowContext(ctx, `
	 SELECT EXISTS(SELECT FROM huetix_m0.bnb_gross_pilot
	       g JOIN huetix_m0.callback_versions c ON (g.project_id,g.callback_version)=(c.project_id,c.version)
	       WHERE g.singleton AND (g.project_id,g.recipient,g.callback_version,g.source_digest,g.profile)=($1,$2,$3,$4,$5)
	       AND c.destination=$6 AND encode(sha256(convert_to(c.signing_key,'UTF8')),'hex')=$7),
	   NOT EXISTS(SELECT FROM huetix_m0.bnb_gross_pilot)
	   AND NOT EXISTS(SELECT FROM huetix_m0.bnb_scan_state)
	   AND NOT EXISTS(SELECT FROM huetix_m0.bnb_watch)
	   AND NOT EXISTS(SELECT FROM huetix_m0.bnb_observations)
	   AND NOT EXISTS(SELECT FROM huetix_m0.orders WHERE method='bsc.bnb')`,
		p.Project, p.Recipient, p.CallbackVersion, p.SourceDigest, bnbsource.GrossDirectProfile, p.Destination, p.KeyDigest).Scan(&match, &virgin)
	if err != nil {
		return false, ErrUnavailable
	}
	if !match && !virgin {
		return false, ErrConflict
	}
	// A successor is compatibility for an admitted BNB lane, not an
	// authorization to create new native scope.
	if !match && p.USDCSuccessorCallbackVersion != 0 {
		return false, ErrInvalid
	}
	if match {
		var dbScope bool
		err = q.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.bnb_watch)=1
		  AND EXISTS(SELECT FROM huetix_m0.bnb_watch w JOIN huetix_m0.bnb_scan_state s ON s.singleton
		        WHERE (w.project_id,w.recipient)=($1,$2) AND w.start_height=s.initial_height+1
		          AND w.start_parent_hash=s.initial_hash AND s.watch_generation=1)`, p.Project, p.Recipient).Scan(&dbScope)
		if err != nil {
			return false, ErrUnavailable
		}
		if !dbScope {
			return false, ErrConflict
		}
	}
	return match, nil
}

// AdmitGrossPilot atomically pins a verified wallet and its callback version.
// Workspace enrolls additional wallets at the next block of the durable frontier.
// Provider work happens first, with no SQL locks held.
func (s Store) AdmitGrossPilot(ctx context.Context, p GrossPilot, src *bnbsource.Client, evidence bnbsource.RecipientEvidence) error {
	if s.DB == nil || !p.Validate() || !evidence.ValidFor(src, p.Recipient) {
		return ErrInvalid
	}
	head := evidence.Head()
	if !validAnchor(head.Anchor()) || !validQuantity(head.Timestamp) || head.Height >= math.MaxInt64 {
		return ErrInvalid
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return ErrUnavailable
	}
	defer tx.Rollback()
	// Serialize whole-lane boot even if a conflicting process chooses a
	// different project lock. The project lock also closes setup/key races.
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(760660056002)"); err != nil {
		return ErrUnavailable
	}
	admitted, err := grossPilotState(ctx, tx, p)
	if err != nil || admitted {
		return err
	}
	var destination, key string
	var now time.Time
	err = tx.QueryRowContext(ctx, `
	 SELECT c.destination,c.signing_key,clock_timestamp()
	   FROM huetix_m0.projects x JOIN huetix_m0.callback_versions c ON (x.id,x.callback_version)=(c.project_id,c.version)
	   JOIN huetix_m0.recipients r ON (x.id,x.current_address)=(r.project_id,r.address)
	   JOIN huetix_m0.scan_cursors legacy ON legacy.recipient=r.address
	   WHERE (x.id,x.current_address,x.callback_version)=($1,$2,$3)
	     AND legacy.checked AND NOT legacy.incident AND legacy.gap_from IS NULL AND legacy.gap_to IS NULL
	   FOR UPDATE OF x`, p.Project, p.Recipient, p.CallbackVersion).Scan(&destination, &key, &now)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnknownWatch
	}
	if err != nil {
		return ErrUnavailable
	}
	if p.WorkspaceGeneration > 0 {
		// The owner can withdraw a pending request until this transaction
		// confirms the recipient. Use the same project -> settings lock order.
		var marker int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM huetix_coss.bsc b CROSS JOIN huetix_coss.bsc_methods m
 WHERE b.singleton AND m.bnb_enabled AND (m.project_id,m.bnb_address,m.bnb_version,b.generation)=($1,$2,$3,$4)
 AND encode(sha256(convert_to('huetix/coss/bsc/56/'||b.source_id::text,'UTF8')),'hex')=$5 FOR SHARE OF b`,
			p.Project, p.Recipient, p.CallbackVersion, p.WorkspaceGeneration, p.SourceDigest).Scan(&marker)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUnknownWatch
		}
		if err != nil {
			return ErrUnavailable
		}
	}
	blockAt := time.Unix(int64(head.Timestamp), 0).UTC()
	sum := sha256.Sum256([]byte(key))
	if destination != p.Destination || hex.EncodeToString(sum[:]) != p.KeyDigest || !qualifiedNativeCallback(destination, key) ||
		blockAt.After(now) || now.Sub(blockAt) > GrossProofLifetime {
		return ErrInvalid
	}
	start := head.Anchor()
	bootstrap := true
	if p.WorkspaceGeneration > 0 {
		cur, err := readCursor(ctx, tx, true)
		switch {
		case err == nil:
			if cur.heldHash.Valid {
				return ErrFrontierHeld
			}
			if cur.probeChecking {
				return ErrFrontierProbePending
			}
			if cur.generation >= bnbsource.MaxWatched || cur.anchor.Height == math.MaxInt64 {
				return ErrCapacity
			}
			if head.Height < cur.anchor.Height || (head.Height == cur.anchor.Height &&
				(head.Hash != cur.anchor.Hash || head.Timestamp != cur.blockTime)) {
				return ErrStale
			}
			start, bootstrap = cur.anchor, false
		case errors.Is(err, ErrUninitialized):
			var virgin bool
			if tx.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT FROM huetix_m0.bnb_watch)
			  AND NOT EXISTS(SELECT FROM huetix_m0.bnb_observations)
			  AND NOT EXISTS(SELECT FROM huetix_m0.orders WHERE method='bsc.bnb')`).Scan(&virgin) != nil {
				return ErrUnavailable
			}
			if !virgin {
				return ErrConflict
			}
		default:
			return err
		}
	}
	if bootstrap {
		if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.bnb_scan_state
		  (singleton,initial_height,initial_hash,initial_time,height,block_hash,block_time,watch_generation)
		  VALUES (true,$1,$2,$3,$1,$2,$3,1)`, int64(head.Height), head.Hash, int64(head.Timestamp)); err != nil {
			return ErrUnavailable
		}
	} else if _, err = tx.ExecContext(ctx, `UPDATE huetix_m0.bnb_scan_state SET watch_generation=watch_generation+1 WHERE singleton`); err != nil {
		return ErrUnavailable
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.bnb_watch (project_id,recipient,start_height,start_parent_hash)
	  VALUES($1,$2,$3,$4)`, p.Project, p.Recipient, int64(start.Height+1), start.Hash); err != nil {
		return ErrUnavailable
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.bnb_settlement_fences(project_id,recipient)
	  VALUES($1,$2)`, p.Project, p.Recipient); err != nil {
		return ErrUnavailable
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.bnb_gross_pilot
	   (singleton,profile,project_id,recipient,callback_version,callback_profile,source_digest)
	   VALUES(true,$1,$2,$3,$4,$5,$6)`, bnbsource.GrossDirectProfile, p.Project, p.Recipient, p.CallbackVersion, NativeCallbackProfile, p.SourceDigest); err != nil {
		return ErrUnavailable
	}
	if tx.Commit() != nil {
		if same, e := s.GrossPilotState(ctx, p); e == nil && same {
			return nil
		}
		return ErrCommitUnknown
	}
	return nil
}

// A new Workspace project may join a covered frontier that already serves other
// wallets. Admission still refuses an unlabelled or differently bound watch
// for this project, even while the other projects continue to settle.
func workspaceGrossPilotState(ctx context.Context, q nativeQueryer, p GrossPilot) (bool, error) {
	var match, unbound bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_m0.bnb_gross_pilot g
	  JOIN huetix_m0.callback_versions c ON (g.project_id,g.callback_version)=(c.project_id,c.version)
	  JOIN huetix_m0.bnb_watch w ON (w.project_id,w.recipient)=(g.project_id,g.recipient)
	  JOIN huetix_m0.bnb_settlement_fences f ON (f.project_id,f.recipient)=(w.project_id,w.recipient)
	  CROSS JOIN huetix_m0.bnb_scan_state s
	  WHERE s.singleton AND w.start_height BETWEEN s.initial_height+1 AND s.height+1
	    AND (g.project_id,g.recipient,g.callback_version,g.source_digest,g.profile,g.callback_profile)=($1,$2,$3,$4,$5,$6)
	    AND c.destination=$7 AND encode(sha256(convert_to(c.signing_key,'UTF8')),'hex')=$8),
	 NOT EXISTS(SELECT FROM huetix_m0.bnb_watch w WHERE w.project_id=$1 OR w.recipient=$2)`,
		p.Project, p.Recipient, p.CallbackVersion, p.SourceDigest, bnbsource.GrossDirectProfile,
		NativeCallbackProfile, p.Destination, p.KeyDigest).Scan(&match, &unbound)
	if err != nil {
		return false, ErrUnavailable
	}
	if !match && !unbound {
		return false, ErrConflict
	}
	return match, nil
}
