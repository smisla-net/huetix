// Package bnbstore persists observed BNB evidence. It never starts a worker,
// applies a migration, creates an invoice, or books a payment.
package bnbstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
)

var (
	ErrInvalid       = errors.New("invalid BNB cursor, watch, or block")
	ErrUnavailable   = errors.New("BNB store unavailable")
	ErrUninitialized = errors.New("BNB cursor not initialized")
	ErrUnknownWatch  = errors.New("BNB recipient is not assigned to this project")
	ErrCapacity      = errors.New("BNB watch capacity reached")
	ErrStale         = errors.New("BNB cursor or watch snapshot is stale")
	ErrConflict      = errors.New("BNB durable source evidence conflicts")
	ErrCommitUnknown = errors.New("BNB commit result unknown")
	ErrFrontierHeld  = errors.New("BNB finalized frontier is held")
)

const maxWei = "115792089237316195423570985008687907853269984665640564039457584007913129639935"

type Store struct{ DB *sql.DB }

type Watch struct {
	ProjectID, Recipient string
	StartHeight          uint64 // inclusive: first block not yet covered for this watch
	StartParentHash      string // durable known hash at StartHeight-1
}

type Snapshot struct {
	Anchor       bnbsource.Anchor
	BlockTime    uint64
	Generation   int64
	Held         bool    // a corroborated contradiction froze this common frontier
	HoldScoped   bool    // both per-watch issuance and settlement are held
	ProbePending bool    // no successor may automatically clear this checking ticket
	Watches      []Watch // ordered by canonical recipient; do not mutate
}

func (s Snapshot) Addresses() []string {
	recipients := make([]string, 0, len(s.Watches))
	for _, w := range s.Watches {
		recipients = append(recipients, w.Recipient)
	}
	return recipients
}

type cursor struct {
	anchor                       bnbsource.Anchor
	blockTime                    uint64
	generation                   int64
	lastGeneration               sql.NullInt64
	lastDigest                   []byte
	heldHash                     sql.NullString
	probeTicket                  sql.NullString
	probeChecking, holdScoped    bool
	acceptedHeight, acceptedTime sql.NullInt64
	acceptedHash                 sql.NullString
}

// Initialize accepts a boundary created by the trusted BNB source. Repeating
// the original boundary is a no-op. Existing data never resets to a new tip.
func (s Store) Initialize(ctx context.Context, bound bnbsource.Boundary) error {
	head := bound.Head()
	if !validAnchor(head.Anchor()) || !validQuantity(head.Timestamp) {
		return ErrInvalid
	}
	if s.DB == nil {
		return ErrUnavailable
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return ErrUnavailable
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `
INSERT INTO huetix_m0.bnb_scan_state(singleton,initial_height,initial_hash,initial_time,height,block_hash,block_time)
VALUES (TRUE,$1,$2,$3,$1,$2,$3) ON CONFLICT(singleton) DO NOTHING`,
		int64(head.Height), head.Hash, int64(head.Timestamp))
	if err != nil {
		return ErrUnavailable
	}
	n, err := res.RowsAffected()
	if err != nil {
		return ErrUnavailable
	}
	if n == 0 {
		var same bool
		err := tx.QueryRowContext(ctx, `SELECT initial_height=$1 AND initial_hash=$2 AND initial_time=$3
FROM huetix_m0.bnb_scan_state WHERE singleton`, int64(head.Height), head.Hash, int64(head.Timestamp)).Scan(&same)
		if err != nil {
			return ErrUnavailable
		}
		if !same {
			return ErrConflict
		}
		return nil
	}
	if tx.Commit() != nil {
		return ErrCommitUnknown
	}
	return nil
}

// Register only enrolls an already assigned BSC recipient. Its start boundary
// is fixed by the current durable cursor, never by an unverified client tip.
// The issuer checks source readiness separately before publishing an invoice.
func (s Store) Register(ctx context.Context, project, recipient string) (Watch, error) {
	if !validProject(project) || !validRecipient(recipient) {
		return Watch{}, ErrInvalid
	}
	if s.DB == nil {
		return Watch{}, ErrUnavailable
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Watch{}, ErrUnavailable
	}
	defer tx.Rollback()
	cur, err := readCursor(ctx, tx, true)
	if err != nil {
		return Watch{}, err
	}
	w := Watch{Recipient: recipient}
	err = tx.QueryRowContext(ctx, `SELECT project_id,start_height,start_parent_hash
FROM huetix_m0.bnb_watch WHERE recipient=$1`, recipient).Scan(&w.ProjectID, &w.StartHeight, &w.StartParentHash)
	if err == nil {
		if w.ProjectID != project {
			return Watch{}, ErrUnknownWatch
		}
		if !validWatch(w, cur.anchor) {
			return Watch{}, ErrConflict
		}
		return w, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Watch{}, ErrUnavailable
	}
	if cur.heldHash.Valid {
		return Watch{}, ErrFrontierHeld
	}
	if cur.probeChecking {
		return Watch{}, ErrFrontierProbePending
	}
	if cur.generation >= bnbsource.MaxWatched || cur.anchor.Height == math.MaxInt64 {
		return Watch{}, ErrCapacity
	}
	err = tx.QueryRowContext(ctx, `
INSERT INTO huetix_m0.bnb_watch(recipient,project_id,start_height,start_parent_hash)
SELECT address,project_id,$3,$4 FROM huetix_m0.recipients
WHERE address=$1 AND project_id=$2 RETURNING project_id,start_height,start_parent_hash`,
		recipient, project, int64(cur.anchor.Height+1), cur.anchor.Hash).
		Scan(&w.ProjectID, &w.StartHeight, &w.StartParentHash)
	if errors.Is(err, sql.ErrNoRows) {
		return Watch{}, ErrUnknownWatch
	}
	if err != nil {
		return Watch{}, ErrUnavailable
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO huetix_m0.bnb_settlement_fences(project_id,recipient) VALUES($1,$2)`, project, recipient); err != nil {
		return Watch{}, ErrUnavailable
	}
	if _, err := tx.ExecContext(ctx, `UPDATE huetix_m0.bnb_scan_state
SET watch_generation=watch_generation+1 WHERE singleton`); err != nil {
		return Watch{}, ErrUnavailable
	}
	if tx.Commit() != nil {
		return Watch{}, ErrCommitUnknown
	}
	return w, nil
}

// Snapshot reads the cursor and all watches from one database snapshot. A
// registration committed while the caller reads the next block invalidates
// the old membership; it cannot advance without scanning the new recipient.
func (s Store) Snapshot(ctx context.Context) (Snapshot, error) {
	if s.DB == nil {
		return Snapshot{}, ErrUnavailable
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return Snapshot{}, ErrUnavailable
	}
	defer tx.Rollback()
	cur, err := readCursor(ctx, tx, false)
	if err != nil {
		return Snapshot{}, err
	}
	watches, err := readWatches(ctx, tx, cur)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{Anchor: cur.anchor, BlockTime: cur.blockTime, Generation: cur.generation, Held: cur.heldHash.Valid, HoldScoped: cur.holdScoped, ProbePending: cur.probeChecking, Watches: watches}, nil
}

// CommitBlock persists exactly one validated source block and all of its native
// observations in one transaction. Call only with a CoveredBlock returned by
// bnbsource.ReadBlock for this snapshot; this is not an HTTP input surface.
// The bool is false for a provably identical retry of the last committed block.
func (s Store) CommitBlock(ctx context.Context, expected Snapshot, block bnbsource.CoveredBlock) (bool, error) {
	projectByAddress, digest, err := evidence(expected, block)
	if err != nil {
		return false, err
	}
	if s.DB == nil {
		return false, ErrUnavailable
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, ErrUnavailable
	}
	defer tx.Rollback()
	cur, err := readCursor(ctx, tx, true)
	if err != nil {
		return false, err
	}
	head := block.Header
	if cur.anchor.Height == head.Height {
		if cur.anchor.Hash != head.Hash || cur.blockTime != head.Timestamp {
			return false, ErrConflict
		}
		if !cur.lastGeneration.Valid || cur.lastGeneration.Int64 != expected.Generation {
			return false, ErrStale
		}
		if !bytes.Equal(cur.lastDigest, digest[:]) {
			return false, ErrConflict
		}
		return false, nil
	}
	if cur.heldHash.Valid {
		return false, ErrFrontierHeld
	}
	if cur.probeChecking {
		return false, ErrFrontierProbePending
	}
	if cur.anchor.Height != expected.Anchor.Height || cur.generation != expected.Generation {
		return false, ErrStale
	}
	if cur.anchor.Hash != expected.Anchor.Hash || cur.blockTime != expected.BlockTime {
		return false, ErrConflict
	}
	durable, err := readWatches(ctx, tx, cur)
	if err != nil {
		return false, err
	}
	if !slices.Equal(durable, expected.Watches) {
		return false, ErrConflict
	}

	for _, event := range block.Events {
		args := []any{int64(event.ChainID), event.Method, event.TxHash, int64(event.Height),
			event.BlockHash, int64(event.Timestamp), int64(event.TxIndex), event.Sender, event.Recipient,
			projectByAddress[event.Recipient], event.RawAmount}
		res, err := tx.ExecContext(ctx, `
INSERT INTO huetix_m0.bnb_observations
    (chain_id,method,tx_hash,block_height,block_hash,block_time,tx_index,sender,recipient,project_id,raw_wei)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11::text::numeric) ON CONFLICT DO NOTHING`, args...)
		if err != nil {
			return false, ErrUnavailable
		}
		n, err := res.RowsAffected()
		if err != nil {
			return false, ErrUnavailable
		}
		if n == 1 {
			continue
		}
		if n != 0 {
			return false, ErrConflict
		}
		// Catch-up may encounter an observation persisted before this
		// stock frontier reached the block. A conflicted insert does not
		// establish whether this hash or this block position was taken.
		// Only the full tuple from this verified block may be retained.
		// Never overwrite a fact or consider partial equality a replay.
		var identical bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM huetix_m0.bnb_observations
WHERE (chain_id,method,tx_hash,block_height,block_hash,block_time,tx_index,sender,recipient,project_id,raw_wei)
    = ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11::text::numeric))`, args...).Scan(&identical); err != nil {
			return false, ErrUnavailable
		}
		if !identical {
			return false, ErrConflict
		}
	}
	// All verified events now have one exact observation (the hash and
	// height/index keys are unique). A further row at this height cannot
	// belong to that roster and must not cross the settlement frontier,
	// including when the verified roster is empty. The height/index key
	// bounds the scan to len(block.Events)+1 rows under the cursor lock.
	var extra bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
    SELECT 1 FROM huetix_m0.bnb_observations WHERE block_height=$1
    ORDER BY tx_index LIMIT 1 OFFSET $2)`, int64(head.Height), int64(len(block.Events))).Scan(&extra); err != nil {
		return false, ErrUnavailable
	}
	if extra {
		return false, ErrConflict
	}
	res, err := tx.ExecContext(ctx, `
UPDATE huetix_m0.bnb_scan_state
SET height=$1,block_hash=$2,block_time=$3,last_generation=$4,last_digest=$5
WHERE singleton AND height=$6 AND block_hash=$7 AND block_time=$8 AND watch_generation=$4`,
		int64(head.Height), head.Hash, int64(head.Timestamp), expected.Generation, digest[:],
		int64(expected.Anchor.Height), expected.Anchor.Hash, int64(expected.BlockTime))
	if err != nil {
		return false, ErrUnavailable
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, ErrUnavailable
	}
	if n != 1 {
		return false, ErrStale
	}
	if tx.Commit() != nil {
		return false, ErrCommitUnknown
	}
	return true, nil
}

const cursorSelect = `SELECT height,block_hash,block_time,watch_generation,last_generation,last_digest,held_hash,probe_ticket,probe_checking,hold_scoped,accepted_height,accepted_hash,accepted_time
FROM huetix_m0.bnb_scan_state WHERE singleton`

func readCursor(ctx context.Context, tx *sql.Tx, lock bool) (cursor, error) {
	base := cursorSelect
	if lock {
		base += " FOR UPDATE"
	}
	var cur cursor
	err := scanCursor(tx.QueryRowContext(ctx, base), &cur)
	return cur, err
}

func scanCursor(row *sql.Row, cur *cursor) error {
	err := row.Scan(&cur.anchor.Height, &cur.anchor.Hash, &cur.blockTime,
		&cur.generation, &cur.lastGeneration, &cur.lastDigest, &cur.heldHash,
		&cur.probeTicket, &cur.probeChecking, &cur.holdScoped, &cur.acceptedHeight, &cur.acceptedHash, &cur.acceptedTime)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUninitialized
	}
	if err != nil {
		return ErrUnavailable
	}
	if !validAnchor(cur.anchor) || !validQuantity(cur.blockTime) || cur.generation < 0 || cur.generation > bnbsource.MaxWatched {
		return ErrConflict
	}
	return nil
}

func readWatches(ctx context.Context, tx *sql.Tx, cur cursor) ([]Watch, error) {
	rows, err := tx.QueryContext(ctx, `SELECT project_id,recipient,start_height,start_parent_hash
FROM huetix_m0.bnb_watch ORDER BY recipient LIMIT 129`)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rows.Close()
	var watches []Watch
	for rows.Next() {
		var w Watch
		if err := rows.Scan(&w.ProjectID, &w.Recipient, &w.StartHeight, &w.StartParentHash); err != nil {
			return nil, ErrUnavailable
		}
		if !validWatch(w, cur.anchor) {
			return nil, ErrConflict
		}
		watches = append(watches, w)
	}
	if rows.Err() != nil {
		return nil, ErrUnavailable
	}
	if int64(len(watches)) != cur.generation {
		return nil, ErrConflict
	}
	return watches, nil
}

func evidence(s Snapshot, block bnbsource.CoveredBlock) (map[string]string, [32]byte, error) {
	var none [32]byte
	h := block.Header
	if !validAnchor(s.Anchor) || s.Anchor.Height == math.MaxInt64 || !validQuantity(s.BlockTime) ||
		!validAnchor(h.Anchor()) || h.Height != s.Anchor.Height+1 || h.ParentHash != s.Anchor.Hash ||
		!validQuantity(h.Timestamp) || h.Timestamp < s.BlockTime || h.Hash == h.ParentHash ||
		s.Generation < 1 || s.Generation > bnbsource.MaxWatched || s.Generation != int64(len(s.Watches)) ||
		block.Transactions > bnbsource.MaxTransactions || uint64(len(block.Events)) > block.Transactions {
		return nil, none, ErrInvalid
	}
	projects := make(map[string]string, len(s.Watches))
	prior := ""
	for _, w := range s.Watches {
		if !validWatch(w, s.Anchor) || w.Recipient <= prior {
			return nil, none, ErrInvalid
		}
		projects[w.Recipient] = w.ProjectID
		prior = w.Recipient
	}
	txSeen := make(map[string]bool, len(block.Events))
	for i, e := range block.Events {
		if e.ChainID != bnbsource.ChainID || e.Method != bnbsource.Method ||
			e.Height != h.Height || e.BlockHash != h.Hash || e.Timestamp != h.Timestamp ||
			e.TxIndex >= block.Transactions || (i > 0 && e.TxIndex <= block.Events[i-1].TxIndex) ||
			!validHex(e.TxHash, 64) || txSeen[e.TxHash] || !validHex(e.Sender, 40) ||
			e.Recipient == e.Sender || projects[e.Recipient] == "" || !validWei(e.RawAmount) {
			return nil, none, ErrInvalid
		}
		txSeen[e.TxHash] = true
	}
	if len(block.Events) == 0 {
		block.Events = nil // semantic empty and nil are the same verified block
	}
	canonical, err := json.Marshal(struct {
		Prior Snapshot
		Block bnbsource.CoveredBlock
	}{s, block})
	if err != nil {
		return nil, none, ErrInvalid
	}
	return projects, sha256.Sum256(canonical), nil
}

func validAnchor(a bnbsource.Anchor) bool { return validQuantity(a.Height) && validHex(a.Hash, 64) }
func validQuantity(n uint64) bool         { return n > 0 && n <= math.MaxInt64 }
func validRecipient(s string) bool {
	return validHex(s, 40) && !strings.HasPrefix(s, "0x"+strings.Repeat("0", 36))
}
func validProject(s string) bool { return strings.HasPrefix(s, "prj_") && hexDigits(s[4:], 32) }
func validWatch(w Watch, a bnbsource.Anchor) bool {
	return validProject(w.ProjectID) && validRecipient(w.Recipient) && w.StartHeight > 1 &&
		validQuantity(w.StartHeight) && w.StartHeight <= a.Height+1 && validHex(w.StartParentHash, 64) &&
		(w.StartHeight < a.Height+1 || w.StartParentHash == a.Hash)
}

func validHex(s string, n int) bool {
	return strings.HasPrefix(s, "0x") && hexDigits(s[2:], n) && strings.ContainsAny(s[2:], "123456789abcdef")
}

func hexDigits(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := range s {
		b := s[i]
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
			return false
		}
	}
	return true
}

func validWei(s string) bool {
	if len(s) == 0 || len(s) > len(maxWei) || s[0] == '0' || (len(s) == len(maxWei) && s > maxWei) {
		return false
	}
	for i := range s {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
