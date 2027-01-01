package scanner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

const SchemaSQL = `
CREATE TABLE IF NOT EXISTS huetix_m0.scan_cursors (
 recipient text PRIMARY KEY REFERENCES huetix_m0.recipients(address),
 height bigint NOT NULL CHECK(height>=0), block_hash text NOT NULL,
 incident boolean NOT NULL DEFAULT false, checked boolean NOT NULL DEFAULT false, gap_from bigint, gap_to bigint, last_error text);
CREATE TABLE IF NOT EXISTS huetix_m0.inbox (
 chain_id bigint NOT NULL CHECK(chain_id=56), tx_hash text NOT NULL, ordinal bigint NOT NULL CHECK(ordinal>=0),
 contract text NOT NULL, topics jsonb NOT NULL, data text NOT NULL, sender text NOT NULL,
 recipient text NOT NULL REFERENCES huetix_m0.recipients(address),
 raw_amount numeric(78,0) NOT NULL CHECK(raw_amount>=0),
 block_hash text NOT NULL, block_height bigint NOT NULL, block_time bigint NOT NULL,
 tx_index bigint NOT NULL, global_index bigint NOT NULL,
 state text NOT NULL DEFAULT 'pending', incident boolean NOT NULL DEFAULT false,
 PRIMARY KEY(chain_id,tx_hash,ordinal));
CREATE INDEX IF NOT EXISTS m0_scan_cursor_due ON huetix_m0.scan_cursors(height,recipient) WHERE NOT incident;
CREATE INDEX IF NOT EXISTS m0_scan_inbox_recipient_height ON huetix_m0.inbox(recipient,block_height);
CREATE INDEX IF NOT EXISTS m0_inbox_pending ON huetix_m0.inbox(block_height,tx_index,ordinal) WHERE state='pending' AND NOT incident;
CREATE TABLE IF NOT EXISTS huetix_m0.scan_incidents (
 recipient text NOT NULL REFERENCES huetix_m0.recipients(address),
 cursor_height bigint NOT NULL, kind text NOT NULL, tx_hash text NOT NULL DEFAULT '', ordinal bigint NOT NULL DEFAULT -1,
 observed jsonb NOT NULL, recorded_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(recipient,cursor_height,kind,tx_hash,ordinal));
`

var ErrStale = errors.New("scanner cursor was advanced by another worker")

type PGStore struct{ DB *sql.DB }

// RegisterNew establishes a start boundary only for never-issued recipients.
// Issuance takes the same recipient row lock. A non-null stored start with no
// cursor, or an existing invoice with unknown start, is never reset to head.
func (p PGStore) RegisterNew(ctx context.Context, h Header) error {
	if !goodHeader(h) || h.Height >= 1<<63-1 {
		return ErrInvalid
	}
	tx, e := p.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	rows, e := tx.QueryContext(ctx, `SELECT r.address FROM huetix_m0.recipients r
 WHERE r.start_height IS NULL AND NOT EXISTS(SELECT 1 FROM huetix_m0.orders o WHERE o.recipient=r.address)
 AND NOT EXISTS(SELECT 1 FROM huetix_m0.scan_cursors c WHERE c.recipient=r.address)
 ORDER BY r.address LIMIT 256 FOR UPDATE OF r SKIP LOCKED`)
	if e != nil {
		return e
	}
	var as []string
	for rows.Next() {
		var a string
		if e = rows.Scan(&a); e != nil {
			rows.Close()
			return e
		}
		as = append(as, a)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	for _, a := range as {
		if !hexN(a, 20) {
			return ErrInvalid
		}
		res, err := tx.ExecContext(ctx, `UPDATE huetix_m0.recipients r SET start_height=$2 WHERE address=$1 AND start_height IS NULL
   AND NOT EXISTS(SELECT 1 FROM huetix_m0.orders o WHERE o.recipient=r.address)`, a, h.Height+1)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			continue
		}
		if _, e = tx.ExecContext(ctx, `INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash) VALUES ($1,$2,$3)`, a, h.Height, h.Hash); e != nil {
			return e
		}
	}
	return tx.Commit()
}
func (p PGStore) Snapshot(ctx context.Context) ([]Cursor, error) {
	rows, e := p.DB.QueryContext(ctx, `WITH first AS (
 SELECT height,block_hash FROM huetix_m0.scan_cursors WHERE NOT incident ORDER BY height,recipient LIMIT 1)
 SELECT recipient,c.height,c.block_hash FROM huetix_m0.scan_cursors c JOIN first f USING(height,block_hash)
 WHERE NOT c.incident ORDER BY c.recipient LIMIT 256`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []Cursor
	for rows.Next() {
		var c Cursor
		if e = rows.Scan(&c.Recipient, &c.Height, &c.Hash); e != nil {
			return nil, e
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// nextCursorHeight is a scheduling hint. The other cohort's hash and
// coverage never qualify this range or take part in its CAS.
func (p PGStore) nextCursorHeight(ctx context.Context, after, before uint64) (uint64, error) {
	var height uint64
	err := p.DB.QueryRowContext(ctx, `SELECT height FROM huetix_m0.scan_cursors
 WHERE NOT incident AND height>$1 AND height<$2 ORDER BY height LIMIT 1`, after, before).Scan(&height)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return height, err
}

func lock(ctx context.Context, tx *sql.Tx, cs []Cursor) error {
	order := append([]Cursor(nil), cs...)
	sort.Slice(order, func(i, j int) bool { return order[i].Recipient < order[j].Recipient })
	for _, c := range order {
		var found string
		e := tx.QueryRowContext(ctx, `SELECT block_hash FROM huetix_m0.scan_cursors WHERE recipient=$1 AND height=$2 AND block_hash=$3 AND NOT incident FOR UPDATE`, c.Recipient, c.Height, c.Hash).Scan(&found)
		if errors.Is(e, sql.ErrNoRows) {
			return ErrStale
		}
		if e != nil {
			return e
		}
	}
	return nil
}
func recordIncident(ctx context.Context, tx *sql.Tx, c Cursor, kind, hash string, ordinal int64, ob []byte) error {
	_, e := tx.ExecContext(ctx, `INSERT INTO huetix_m0.scan_incidents(recipient,cursor_height,kind,tx_hash,ordinal,observed) VALUES ($1,$2,$3,$4,$5,$6::jsonb) ON CONFLICT DO NOTHING`, c.Recipient, c.Height, kind, hash, ordinal, string(ob))
	if e != nil {
		return e
	}
	_, e = tx.ExecContext(ctx, `UPDATE huetix_m0.scan_cursors SET incident=true WHERE recipient=$1`, c.Recipient)
	return e
}
func (p PGStore) Halt(ctx context.Context, cs []Cursor, h Header) error {
	tx, e := p.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = lock(ctx, tx, cs); e != nil {
		return e
	}
	b, _ := json.Marshal(h)
	for _, c := range cs {
		if !goodHeader(h) || h.Height < c.Height || (h.Height == c.Height && h.Hash == c.Hash) {
			return ErrInvalid
		}
		// The durable cursor is the only retained chain anchor. If its hash
		// changed we cannot infer a common ancestor. Hold accepted USDT events
		// for this recipient through H, preserving evidence and dispositions.
		// Other assets have independent cursors even where the inbox is shared.
		// SQL UPDATE takes the same inbox row lock as settlement's SELECT FOR UPDATE:
		// queued keys re-read incident even when selected before this commit.
		// A disagreement strictly above a freshly rechecked anchor does not
		// invalidate earlier payments (the new interval was never committed).
		if h.Height == c.Height {
			if _, e = tx.ExecContext(ctx, `UPDATE huetix_m0.inbox SET incident=true,
			   state=CASE WHEN state='pending' THEN 'incident' ELSE state END
			   WHERE chain_id=56 AND recipient=$1 AND block_height<=$2 AND contract=$3 AND NOT incident`, c.Recipient, c.Height, USDT); e != nil {
				return e
			}
		}
		if _, e = tx.ExecContext(ctx, `UPDATE huetix_m0.scan_cursors c SET
			gap_from=CASE WHEN c.height=$2 THEN LEAST(COALESCE(r.start_height,c.height),c.height) ELSE c.height+1 END,
			gap_to=$2,last_error='contradictory finalized header'
			FROM huetix_m0.recipients r WHERE c.recipient=$1 AND r.address=c.recipient`, c.Recipient, h.Height); e != nil {
			return e
		}
		if e = recordIncident(ctx, tx, c, "finalized_header_changed", "", -1, b); e != nil {
			return e
		}
	}
	return tx.Commit()
}
func (p PGStore) CommitRange(ctx context.Context, cs []Cursor, h Header, evs []Event) error {
	return p.commitRange(ctx, cs, h, evs, true)
}
func (p PGStore) commitAdmissionRange(ctx context.Context, cs []Cursor, h Header, evs []Event) error {
	return p.commitRange(ctx, cs, h, evs, false)
}
func (p PGStore) commitRange(ctx context.Context, cs []Cursor, h Header, evs []Event, allowIncidents bool) error {
	if len(cs) == 0 || !goodHeader(h) {
		return ErrCursor
	}
	tx, e := p.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = lock(ctx, tx, cs); e != nil {
		return e
	}
	cohort := map[string]Cursor{}
	for _, c := range cs {
		if c.Height >= h.Height {
			return ErrCursor
		}
		cohort[c.Recipient] = c
	}
	if _, e = tx.ExecContext(ctx, "SAVEPOINT range_inbox"); e != nil {
		return e
	}
	for _, v := range evs {
		c, ok := cohort[v.Recipient]
		if !ok || v.ChainID != ChainID || v.Contract != USDT || v.BlockHeight <= c.Height || v.BlockHeight > h.Height {
			return ErrInvalid
		}
		topics, e := json.Marshal(v.Topics)
		if e != nil {
			return e
		}
		args := []any{v.ChainID, v.TxHash, v.Ordinal, v.Contract, string(topics), v.Data, v.From, v.Recipient, v.RawAmount, v.BlockHash, v.BlockHeight, v.BlockTime, v.TxIndex, v.GlobalIndex}
		res, e := tx.ExecContext(ctx, `INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,block_hash,block_height,block_time,tx_index,global_index)
  VALUES ($1,$2,$3,$4,$5::jsonb,$6,$7,$8,$9::numeric,$10,$11,$12,$13,$14) ON CONFLICT (chain_id,tx_hash,ordinal) DO NOTHING`, args...)
		if e != nil {
			return e
		}
		cnt, e := res.RowsAffected()
		if e != nil {
			return e
		}
		if cnt == 1 {
			continue
		}
		var same bool
		var originalRecipient, originalContract string
		e = tx.QueryRowContext(ctx, `SELECT recipient, contract, NOT incident AND (contract,topics,data,sender,recipient,raw_amount,block_hash,block_height,block_time,tx_index,global_index)
  = ($4,$5::jsonb,$6,$7,$8,$9::numeric,$10,$11,$12,$13,$14) FROM huetix_m0.inbox WHERE chain_id=$1 AND tx_hash=$2 AND ordinal=$3 FOR UPDATE`, args...).Scan(&originalRecipient, &originalContract, &same)
		if e != nil {
			return e
		}
		if originalContract != USDT {
			// The key is global, but this scanner owns only USDT incidents.
			// Leave the other asset and both cursors intact; the deferred
			// rollback also discards earlier inserts in this range.
			return fmt.Errorf("%w: canonical inbox key belongs to a different contract", ErrInvalid)
		}
		if same {
			continue
		}
		if !allowIncidents {
			// An unestablished source's conflicting replay proves nothing
			// about the saved event. Roll back even earlier inserts in this
			// range, and leave the inbox, gap, and cursor intact.
			return ErrAdmissionContradiction
		}
		if _, e = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT range_inbox"); e != nil {
			return e
		}
		// ROLLBACK TO releases row locks taken after the savepoint. Scope
		// the new UPDATE itself and confirm it found the original asset
		// before recording a durable USDT incident or latching a cursor.
		res, e = tx.ExecContext(ctx, `UPDATE huetix_m0.inbox SET incident=true,state=CASE WHEN state='pending' THEN 'incident' ELSE state END
  WHERE chain_id=$1 AND tx_hash=$2 AND ordinal=$3 AND contract=$4`, v.ChainID, v.TxHash, v.Ordinal, USDT)
		if e != nil {
			return e
		}
		n, e := res.RowsAffected()
		if e != nil {
			return e
		}
		if n != 1 {
			return ErrStale
		}
		b, _ := json.Marshal(v)
		if e = recordIncident(ctx, tx, c, "finalized_payload_changed", v.TxHash, int64(v.Ordinal), b); e != nil {
			return e
		}
		if originalRecipient != v.Recipient {
			var old Cursor
			old.Recipient = originalRecipient
			if e = tx.QueryRowContext(ctx, `SELECT height,block_hash FROM huetix_m0.scan_cursors WHERE recipient=$1 FOR UPDATE`, originalRecipient).Scan(&old.Height, &old.Hash); e != nil {
				return e
			}
			if e = recordIncident(ctx, tx, old, "finalized_payload_changed", v.TxHash, int64(v.Ordinal), b); e != nil {
				return e
			}
		}
		if e = tx.Commit(); e != nil {
			return e
		}
		return fmt.Errorf("%w: inbox payload changed", ErrFinality)
	}
	for _, c := range cs {
		if _, e = tx.ExecContext(ctx, `UPDATE huetix_m0.scan_cursors SET height=$1,block_hash=$2,checked=true,gap_from=NULL,gap_to=NULL,last_error=NULL WHERE recipient=$3`, h.Height, h.Hash, c.Recipient); e != nil {
			return e
		}
	}
	return tx.Commit()
}

func (p PGStore) Gap(ctx context.Context, cs []Cursor, to uint64, reason error) error {
	if len(cs) == 0 {
		return nil
	}
	tx, e := p.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	// Store a bounded, redacted reason and the exact attempted interval. A stale
	// process may not attach its failure to a newer committed cursor.
	msg := reason.Error()
	if len(msg) > 256 {
		msg = msg[:256]
	}
	for _, c := range cs {
		_, e = tx.ExecContext(ctx, `UPDATE huetix_m0.scan_cursors SET gap_from=$4,gap_to=$5,last_error=$6
   WHERE recipient=$1 AND height=$2 AND block_hash=$3 AND NOT incident`, c.Recipient, c.Height, c.Hash, c.Height+1, max(to, c.Height+1), msg)
		if e != nil {
			return e
		}
	}
	return tx.Commit()
}
