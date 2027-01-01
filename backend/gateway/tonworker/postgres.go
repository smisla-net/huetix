package tonworker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/tonsource"
)

type querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const readWatch = `SELECT trunc(w.last_lt)::text,w.last_hash,w.last_fingerprint,w.mc_seqno,w.source_profile,
  coalesce(trunc(b.head_lt)::text,''),b.head_hash,b.head_fingerprint,coalesce(b.pin_mc_seqno,0),coalesce(b.pin_at,'epoch'),coalesce(b.head_receive_ready,false),
  coalesce(trunc(b.next_lt)::text,''),b.next_hash
 FROM huetix_m0.ton_watch w LEFT JOIN huetix_m0.ton_backfill b USING(network,account_raw)
 WHERE w.network='ton-mainnet' AND w.account_raw=$1 AND NOT w.incident`

func readOne(ctx context.Context, q querier, raw string, lock bool) (p progress, e error) {
	if lock {
		// Take the watch lock as one statement, then read the backfill in a
		// fresh READ COMMITTED snapshot. A join in the locking statement
		// could observe stale progress after waiting on another writer.
		var found int
		e = q.QueryRowContext(ctx, `SELECT 1 FROM huetix_m0.ton_watch WHERE network='ton-mainnet'
            AND account_raw=$1 AND NOT incident FOR UPDATE`, raw).Scan(&found)
		if errors.Is(e, sql.ErrNoRows) {
			return p, nil
		}
		if e != nil {
			return p, e
		}
	}
	var lt, head, next string
	var h, hHead, hNext []byte
	e = q.QueryRowContext(ctx, readWatch, raw).Scan(&lt, &h, &p.cert, &p.mc, &p.profile, &head, &hHead, &p.headCert, &p.pinMC, &p.pinTime, &p.receiveReady, &next, &hNext)
	if errors.Is(e, sql.ErrNoRows) {
		return p, nil
	}
	if e != nil {
		return p, e
	}
	p.exists = true
	p.last, e = cursor(lt, h)
	if e != nil {
		return p, e
	}
	if head != "" {
		p.running = true
		p.head, e = cursor(head, hHead)
		if e != nil {
			return p, e
		}
		p.next, e = cursor(next, hNext)
		if e != nil {
			return p, e
		}
	}
	return p, nil
}
func (w *Worker) read(ctx context.Context, raw string) (progress, error) {
	return readOne(ctx, w.db, raw, false)
}

func (w *Worker) bootstrap(ctx context.Context, stream watchStream, b tonsource.Boundary, head tonsource.Cursor, cert []byte, canReceive bool) error {
	r, e := w.db.ExecContext(ctx, `INSERT INTO huetix_m0.ton_watch(network,account_raw,last_lt,last_hash,last_fingerprint,mc_seqno,source_profile,checked_at,receive_ready,source_state,method,jetton_owner_raw)
 SELECT 'ton-mainnet',$1,$2::text::numeric,$3,$4,$5,$6,clock_timestamp(),$7,CASE WHEN $7::boolean THEN 'ready' ELSE 'unsupported_wallet' END,$8,CASE WHEN $8='usdt.ton' THEN $9::text END
 WHERE NOT EXISTS(SELECT 1 FROM huetix_m0.orders WHERE ton_receiving_account=$1 AND method=$8)
 ON CONFLICT(network,account_raw) DO NOTHING`, stream.raw, textLT(head), hashBytes(head), cert, b.MCSeqno, b.Profile, canReceive, stream.method, stream.ownerRaw)
	if e != nil {
		return e
	}
	n, e := r.RowsAffected()
	if e != nil {
		return e
	}
	if n != 1 {
		return tonsource.ErrHistoryGap
	}
	return nil
}
func (w *Worker) refresh(ctx context.Context, raw string, p progress, b tonsource.Boundary, canReceive bool) (bool, error) {
	r, e := w.db.ExecContext(ctx, `UPDATE huetix_m0.ton_watch SET mc_seqno=$5,checked_at=clock_timestamp(),receive_ready=$6,source_state=CASE WHEN $6::boolean THEN 'ready' ELSE 'unsupported_wallet' END
 WHERE network='ton-mainnet' AND account_raw=$1 AND last_lt=$2::text::numeric AND last_hash IS NOT DISTINCT FROM $3::bytea
 AND last_fingerprint IS NOT DISTINCT FROM $4::bytea AND NOT incident AND mc_seqno<=$5
 AND NOT EXISTS(SELECT 1 FROM huetix_m0.ton_backfill WHERE network='ton-mainnet' AND account_raw=$1)`, raw, textLT(p.last), hashBytes(p.last), p.cert, b.MCSeqno, canReceive)
	if e != nil {
		return false, e
	}
	n, e := r.RowsAffected()
	return n == 1 && e == nil, e
}
func (w *Worker) begin(ctx context.Context, raw string, prior progress, b tonsource.Boundary, head tonsource.Cursor, cert []byte, canReceive bool) (opened bool, err error) {
	tx, e := w.db.BeginTx(ctx, nil)
	if e != nil {
		return false, e
	}
	defer tx.Rollback()
	p, e := readOne(ctx, tx, raw, true)
	if e != nil {
		return false, e
	}
	if !p.exists || p.running || p.last != prior.last || p.mc > b.MCSeqno || p.profile != b.Profile {
		return false, nil
	}
	_, e = tx.ExecContext(ctx, `INSERT INTO huetix_m0.ton_backfill(network,account_raw,head_lt,head_hash,head_fingerprint,pin_mc_seqno,pin_at,next_lt,next_hash,head_receive_ready)
 VALUES('ton-mainnet',$1,$2::text::numeric,$3,$4,$5,$6,$2::text::numeric,$3,$7)`, raw, textLT(head), hashBytes(head), cert, b.MCSeqno, b.Time, canReceive)
	if e != nil {
		return false, e
	}
	if e = tx.Commit(); e != nil {
		return false, e
	}
	return true, nil
}

func (w *Worker) hold(ctx context.Context, raw string, prior progress, item tonsource.Transaction, reason string, expected ...tonsource.Cursor) error {
	tx, e := w.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	p, e := readOne(ctx, tx, raw, true)
	if e != nil {
		return e
	}
	if !p.exists || p.last != prior.last || p.next != prior.next || p.head != prior.head {
		return nil
	}
	if e = holdTx(ctx, tx, raw, item, reason, expected...); e != nil {
		return e
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	return tonsource.ErrHistoryConflict
}
func holdTx(ctx context.Context, tx *sql.Tx, raw string, item tonsource.Transaction, reason string, expected ...tonsource.Cursor) error {
	evidence := publicEvidence(item)
	var anchor tonsource.Cursor
	if len(expected) > 0 && !expected[0].Empty() {
		anchor = expected[0]
		body, e := json.Marshal(struct {
			SavedLT   string          `json:"saved_lt"`
			SavedHash string          `json:"saved_hash"`
			Alternate json.RawMessage `json:"alternate"`
		}{
			textLT(anchor), hex.EncodeToString(anchor.Hash[:]), json.RawMessage(evidence)})
		if e != nil {
			return e
		}
		evidence = string(body)
	}
	if _, e := tx.ExecContext(ctx, `INSERT INTO huetix_m0.ton_incidents(network,account_raw,tx_hash,observed,reason)
 VALUES('ton-mainnet',$1,$2,$3::text::jsonb,$4) ON CONFLICT DO NOTHING`, raw, hashBytes(item.Cursor), evidence, reason); e != nil {
		return e
	}
	if _, e := tx.ExecContext(ctx, `UPDATE huetix_m0.ton_watch SET incident=true,receive_ready=false,source_state='held' WHERE network='ton-mainnet' AND account_raw=$1`, raw); e != nil {
		return e
	}
	_, e := tx.ExecContext(ctx, `UPDATE huetix_m0.ton_inbox SET incident=true WHERE network='ton-mainnet' AND account_raw=$1
	  AND (tx_hash=$2 OR lt=$3::text::numeric OR (lt=$4::text::numeric AND tx_hash=$5))`, raw, hashBytes(item.Cursor), textLT(item.Cursor), textLT(anchor), hashBytes(anchor))
	return e
}

// A fully validated provider row can be bigger than its audit storage
// envelope because of unrelated metadata. Preserve public raw evidence when
// small, otherwise record an exact digest and its typed immutable coordinates.
// This does not mask a truncated/invalid transport response.
func publicEvidence(item tonsource.Transaction) string {
	const safeRaw = 128 * 1024
	if len(item.Raw) <= safeRaw && json.Valid(item.Raw) {
		return string(item.Raw)
	}
	h := sha256.Sum256(item.Raw)
	raw, _ := json.Marshal(map[string]any{"audit_profile": "ton-evidence-digest-v1", "original_sha256": hex.EncodeToString(h[:]),
		"original_bytes": len(item.Raw), "account": item.Account.Raw(), "lt": textLT(item.Cursor), "tx_hash": hex.EncodeToString(item.Cursor.Hash[:]),
		"now": item.UnixTime, "mc_seqno": item.MCSeqno, "orig_status": item.OrigStatus, "end_status": item.EndStatus})
	return string(raw)
}

func (w *Worker) commitPage(ctx context.Context, raw string, prior progress, page tonsource.Page, items []observation, checkedHead bool) (bool, error) {
	tx, e := w.db.BeginTx(ctx, nil)
	if e != nil {
		return false, e
	}
	defer tx.Rollback()
	p, e := readOne(ctx, tx, raw, true)
	if e != nil {
		return false, e
	}
	if !p.exists || !p.running || p.last != prior.last || p.head != prior.head || p.next != prior.next ||
		p.pinMC != prior.pinMC || !p.pinTime.Equal(prior.pinTime) ||
		!equal(p.headCert, prior.headCert) || p.receiveReady != prior.receiveReady {
		return false, nil
	}
	// A savepoint makes any conflicting page all-or-nothing while allowing
	// the positive contradiction and corresponding hold to become durable.
	if _, e = tx.ExecContext(ctx, `SAVEPOINT verified_page`); e != nil {
		return false, e
	}
	for _, o := range items {
		item := o.transaction
		var inbound []byte
		if item.Inbound != nil {
			inbound = item.Inbound.Hash[:]
		}
		var amount any
		if o.rawAmount != "" {
			amount = o.rawAmount
		}
		var jetOwner, jetMaster, code, mc, qid, forward any
		if j := o.jetton; j != nil {
			jetOwner, jetMaster, code, mc = j.ownerRaw, j.masterRaw, j.codeHash, j.verifiedMC
			if j.queryID != "" {
				qid = j.queryID
			}
			if j.forwardTON != "" {
				forward = j.forwardTON
			}
		}
		r, e := tx.ExecContext(ctx, `INSERT INTO huetix_m0.ton_inbox(network,account_raw,tx_hash,lt,prev_lt,prev_hash,inbound_hash,
 tx_at,mc_seqno,shard,block_seqno,raw_amount,memo,mode,review,source_profile,decoder_version,original,fingerprint,method,
 jetton_owner_raw,jetton_master_raw,jetton_code_hash,jetton_verified_mc,jetton_query_id,jetton_forward_ton)
 VALUES ('ton-mainnet',$1,$2,$3::text::numeric,$4::text::numeric,$5,$6,$7,$8,$9,$10,$11::text::numeric,$12,$13,$14,$15,$16,$17::text::jsonb,$18,
 $19,$20,$21,$22,$23,$24::text::numeric,$25::text::numeric) ON CONFLICT DO NOTHING`, raw, hashBytes(item.Cursor), textLT(item.Cursor),
			textLT(item.Prev), hashBytes(item.Prev), inbound, time.Unix(int64(item.UnixTime), 0).UTC(), item.MCSeqno, item.Block.Shard, item.Block.Seqno,
			amount, o.memo, o.mode, o.review, item.Profile, o.decoder, publicEvidence(item), o.cert, o.method, jetOwner, jetMaster, code, mc, qid, forward)
		if e != nil {
			return false, e
		}
		n, e := r.RowsAffected()
		if e != nil {
			return false, e
		}
		if n == 1 {
			continue
		}
		var same bool
		e = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM huetix_m0.ton_inbox WHERE network='ton-mainnet'
    AND account_raw=$1 AND tx_hash=$2 AND lt=$3::text::numeric AND fingerprint=$4 AND NOT incident)`, raw, hashBytes(item.Cursor), textLT(item.Cursor), o.cert).Scan(&same)
		if e != nil {
			return false, e
		}
		if same {
			continue
		}
		if _, e = tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT verified_page`); e != nil {
			return false, e
		}
		if e = holdTx(ctx, tx, raw, item, "receiving_evidence_changed"); e != nil {
			return false, e
		}
		if e = tx.Commit(); e != nil {
			return false, e
		}
		return false, tonsource.ErrHistoryConflict
	}
	if page.Reached {
		// Until this commit, earlier backward pages are not payable because
		// their LT stays above the public watch cursor. Release the whole
		// continuous interval together; settlement consumes global LT order.
		state := "verifying"
		if checkedHead {
			state = "unsupported_wallet"
			if p.receiveReady {
				state = "ready"
			}
		}
		if _, e = tx.ExecContext(ctx, `UPDATE huetix_m0.ton_watch SET last_lt=$2::text::numeric,last_hash=$3,last_fingerprint=$4,
    mc_seqno=$5,checked_at=clock_timestamp(),receive_ready=$6,source_state=$7 WHERE network='ton-mainnet' AND account_raw=$1`, raw, textLT(p.head), hashBytes(p.head), p.headCert, p.pinMC, checkedHead && p.receiveReady, state); e != nil {
			return false, e
		}
		if _, e = tx.ExecContext(ctx, `DELETE FROM huetix_m0.ton_backfill WHERE network='ton-mainnet' AND account_raw=$1`, raw); e != nil {
			return false, e
		}
	} else {
		if _, e = tx.ExecContext(ctx, `UPDATE huetix_m0.ton_backfill SET next_lt=$2::text::numeric,next_hash=$3
    WHERE network='ton-mainnet' AND account_raw=$1`, raw, textLT(page.Next), hashBytes(page.Next)); e != nil {
			return false, e
		}
	}
	e = tx.Commit()
	return e == nil, e
}

func (w *Worker) noteFailure(ctx context.Context, raw string, began time.Time, err error) error {
	state := "provider_unavailable"
	if errors.Is(err, tonsource.ErrHistoryGap) || errors.Is(err, tonsource.ErrHistoryConflict) {
		state = "source_gap"
	}
	_, writeErr := w.db.ExecContext(ctx, `UPDATE huetix_m0.ton_watch SET source_state=$2
	   WHERE network='ton-mainnet' AND account_raw=$1 AND NOT incident AND checked_at<$3`, raw, state, began)
	return writeErr
}
