package ethdelegated

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

// PGProofQueue is unmounted: it can only be used after the additive delegated
// schema is present and the source/profile has passed admission checks.
type PGProofQueue struct{ DB *sql.DB }

const claimProofQuery = `
WITH next AS (
 SELECT j.tx_id FROM huetix_m0.eth_delegated_job j
 WHERE (j.state='due' AND j.due_at<=clock_timestamp())
    OR (j.state='leased' AND j.lease_until<=clock_timestamp())
 ORDER BY CASE WHEN j.state='due' THEN j.due_at ELSE j.lease_until END,j.tx_id
 LIMIT 1 FOR UPDATE OF j SKIP LOCKED
), claim AS (
 UPDATE huetix_m0.eth_delegated_job j
 SET state='leased',attempts=j.attempts+1,lease_epoch=j.lease_epoch+1,
 lease_until=clock_timestamp()+($1::bigint*interval '1 millisecond'),last_error=''
 FROM next n WHERE j.tx_id=n.tx_id RETURNING j.tx_id,j.lease_epoch,j.attempts
)
SELECT f.tx_id,f.block_hash,f.sender,f.recipient_hex,trunc(f.raw)::text,
       f.block_number,f.block_time,f.tx_index,f.tx_type,f.gas_limit,
       f.finalized_height,f.finalized_hash,f.finalized_time,e.pinned_code,c.lease_epoch,c.attempts
FROM claim c JOIN huetix_m0.eth_delegated_fact f USING(tx_id)
JOIN huetix_m0.eth_delegated_enrollment e ON e.enrollment_id=f.enrollment_id
`

func (q PGProofQueue) Claim(ctx context.Context, lease time.Duration) (Claim, bool, error) {
	if q.DB == nil || lease < 30*time.Second || lease > time.Minute {
		return Claim{}, false, ethsource.ErrInvalid
	}
	var c Claim
	err := q.DB.QueryRowContext(ctx, claimProofQuery, lease.Milliseconds()).Scan(
		&c.Tx.TxHash, &c.Tx.BlockHash, &c.Tx.From, &c.Tx.To, &c.Tx.Raw, &c.Tx.Height, &c.Tx.Time, &c.Tx.TxIndex, &c.Tx.Type, &c.Tx.GasLimit,
		&c.ObservedFinal.Height, &c.ObservedFinal.Hash, &c.ObservedFinal.Time, &c.PinnedCode, &c.LeaseEpoch, &c.Attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return Claim{}, false, nil
	}
	return c, err == nil, err
}

const completeProofClaim = `
UPDATE huetix_m0.eth_delegated_job j
SET state=$3,lease_until=NULL,last_error=$4,due_at=COALESCE($5::timestamptz,j.due_at)
FROM huetix_m0.eth_delegated_fact f JOIN huetix_m0.eth_delegated_enrollment e ON e.enrollment_id=f.enrollment_id
WHERE j.tx_id=$1 AND f.tx_id=j.tx_id AND j.state='leased' AND j.lease_epoch=$2 AND j.lease_until>clock_timestamp()
 AND (f.block_hash,f.sender,f.recipient_hex,f.raw,f.block_number,f.block_time,f.tx_index,f.tx_type,f.gas_limit,
      f.finalized_height,f.finalized_hash,f.finalized_time,e.pinned_code)=
     ($6,$7,$8,$9::text::numeric,$10,$11,$12,$13,$14,$15,$16,$17,$18)
RETURNING j.tx_id
`

const insertPositiveProof = `
INSERT INTO huetix_m0.eth_delegated_positive
(tx_id,trade_id,project_id,recipient_hex,raw,pinned_code,pre_wei,post_wei,gas_used,source_generation,proved_at)
SELECT f.tx_id,f.trade_id,f.project_id,f.recipient_hex,f.raw,e.pinned_code,
       $2::text::numeric,$3::text::numeric,$4,$5,clock_timestamp()
FROM huetix_m0.eth_delegated_fact f JOIN huetix_m0.eth_delegated_enrollment e ON e.enrollment_id=f.enrollment_id
WHERE f.tx_id=$1
`

func (q PGProofQueue) Complete(ctx context.Context, c Claim, outcome Completion) (bool, error) {
	if q.DB == nil || c.LeaseEpoch <= 0 || c.Tx.TxHash == "" {
		return false, ethsource.ErrInvalid
	}
	var state string
	var due any
	var reason any = ""
	switch outcome.Outcome {
	case Positive:
		if outcome.Proof == nil || !exactNet(c.Tx, outcome.Proof) || !outcome.RetryAt.IsZero() || outcome.Category != "" || outcome.SourceGeneration == "" {
			return false, ethsource.ErrInvalid
		}
		state = "positive"
	case Reverted, Outside, FeeRecipient:
		if outcome.Proof != nil || !outcome.RetryAt.IsZero() || outcome.Category != "" {
			return false, ethsource.ErrInvalid
		}
		state, reason = "negative", string(outcome.Outcome)
	case Retry:
		if outcome.Proof != nil || outcome.RetryAt.IsZero() || outcome.Category != "source_rate_limited" && outcome.Category != "evidence_unavailable" {
			return false, ethsource.ErrInvalid
		}
		state, reason, due = "due", outcome.Category, outcome.RetryAt.UTC().Truncate(time.Microsecond)
	default:
		return false, ethsource.ErrInvalid
	}
	conn, e := q.DB.Conn(ctx)
	if e != nil {
		return false, e
	}
	defer conn.Close()
	tx, e := conn.BeginTx(ctx, nil)
	if e != nil {
		return false, e
	}
	defer tx.Rollback()
	var matched string
	e = tx.QueryRowContext(ctx, completeProofClaim, c.Tx.TxHash, c.LeaseEpoch, state, reason, due,
		c.Tx.BlockHash, c.Tx.From, c.Tx.To, c.Tx.Raw, c.Tx.Height, c.Tx.Time, c.Tx.TxIndex, c.Tx.Type, c.Tx.GasLimit,
		c.ObservedFinal.Height, c.ObservedFinal.Hash, c.ObservedFinal.Time, c.PinnedCode).Scan(&matched)
	if errors.Is(e, sql.ErrNoRows) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	if outcome.Outcome == Positive {
		p := outcome.Proof
		r, e := tx.ExecContext(ctx, insertPositiveProof, matched, p.PreWei, p.PostWei, p.GasUsed, outcome.SourceGeneration)
		if e != nil {
			return false, e
		}
		n, e := r.RowsAffected()
		if e != nil {
			return false, e
		}
		if n != 1 {
			return false, ethsource.ErrEvidence
		}
	}
	if e = tx.Commit(); e != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		// Unknown commit response is not permission to create a second proof.
		// If the exact committed result cannot be seen, leave normal lease/
		// state recovery to a later worker rather than retrying this write.
		var done bool
		var pre, post any
		var gas any
		if p := outcome.Proof; p != nil {
			pre, post, gas = p.PreWei, p.PostWei, p.GasUsed
		}
		qe := q.DB.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM huetix_m0.eth_delegated_job j
 WHERE j.tx_id=$1 AND j.lease_epoch=$2 AND j.state=$3 AND j.lease_until IS NULL
 AND j.last_error IS NOT DISTINCT FROM $4::text
 AND ($5::timestamptz IS NULL OR j.due_at=$5::timestamptz)
 AND ($3<>'positive' OR EXISTS(SELECT 1 FROM huetix_m0.eth_delegated_positive p WHERE p.tx_id=j.tx_id
 AND p.pre_wei=$6::text::numeric AND p.post_wei=$7::text::numeric AND p.gas_used=$8 AND p.source_generation=$9)))`,
			matched, c.LeaseEpoch, state, reason, due, pre, post, gas, outcome.SourceGeneration).Scan(&done)
		if qe == nil && done {
			return true, nil
		}
		return false, e
	}
	return true, nil
}
