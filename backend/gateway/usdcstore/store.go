// Package usdcstore persists verified Binance-Peg USDC receiving observations
// on BSC. The observation worker adapts this store to the scanner and restricts
// it to the USDC token scope.
package usdcstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

const (
	Method   = "usdc.bep20"
	Contract = "0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d"
	Decimals = 18
)

var ErrUnknownCommit = errors.New("USDC observation commit outcome unknown")

type Store struct {
	DB    *sql.DB
	Fence *SettlementFence
}

func canonical(s string, bytes int) bool {
	if len(s) != 2+2*bytes || !strings.HasPrefix(s, "0x") {
		return false
	}
	for i := 2; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func nonzero(s string, bytes int) bool { return canonical(s, bytes) && strings.Trim(s[2:], "0") != "" }

func header(h scanner.Header) bool {
	return h.Height < math.MaxInt64 && h.Time > 0 && h.Time <= math.MaxInt64 && nonzero(h.Hash, 32)
}

// Register establishes a durable start for an explicitly approved project and
// recipient. h must already be verified finalized by the caller. Register
// never resets an existing obligation to a more recent node tip.
func (s Store) Register(ctx context.Context, project, recipient string, h scanner.Header) error {
	if s.DB == nil || project == "" || !nonzero(recipient, 20) || !header(h) {
		return scanner.ErrCursor
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO huetix_m0.usdc_scan_cursors(recipient,project_id,start_height,height,block_hash,block_time)
	SELECT address,project_id,$3::bigint+1,$3,$4,$5 FROM huetix_m0.recipients WHERE (address,project_id)=($1,$2)
	ON CONFLICT (recipient) DO NOTHING`, recipient, project, h.Height, h.Hash, h.Time)
	if err != nil {
		return err
	}
	var exists bool
	if err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_m0.usdc_scan_cursors
	 WHERE (recipient,project_id)=($1,$2))`, recipient, project).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return scanner.ErrCursor
	}
	return nil
}

func (s Store) Snapshot(ctx context.Context) ([]scanner.Cursor, error) {
	if s.DB == nil {
		return nil, scanner.ErrCursor
	}
	if s.Fence.full() {
		return nil, ErrSettlementUnverified
	}
	rows, err := s.DB.QueryContext(ctx, `WITH first AS (
	  SELECT height,block_hash FROM huetix_m0.usdc_scan_cursors WHERE NOT incident AND NOT (recipient=ANY(coalesce($1::text[],'{}'))) ORDER BY height,recipient LIMIT 1)
	SELECT recipient,c.height,c.block_hash FROM huetix_m0.usdc_scan_cursors c JOIN first f USING(height,block_hash)
	WHERE NOT c.incident AND NOT (c.recipient=ANY(coalesce($1::text[],'{}'))) ORDER BY c.recipient LIMIT 256`, s.Fence.Skip())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []scanner.Cursor
	for rows.Next() {
		var c scanner.Cursor
		if err := rows.Scan(&c.Recipient, &c.Height, &c.Hash); err != nil {
			return nil, err
		}
		result = append(result, c)
	}
	return result, rows.Err()
}

// CommitObservations stages an already verified, complete USDC-only range.
// Whether a pass has earned authority to put source contradictions on hold is
// explicit. During candidate admission a contradiction aborts without writes.
func (s Store) CommitObservations(ctx context.Context, cs []scanner.Cursor, end scanner.Header,
	events []scanner.Event, established bool) error {
	if s.DB == nil || !header(end) || len(cs) == 0 || len(cs) > 256 || len(events) > 8192 {
		return scanner.ErrCursor
	}
	cohort := make(map[string]scanner.Cursor, len(cs))
	for _, c := range cs {
		if !nonzero(c.Recipient, 20) || !nonzero(c.Hash, 32) || c.Height != cs[0].Height || c.Hash != cs[0].Hash ||
			c.Height >= end.Height || cohort[c.Recipient].Recipient != "" {
			return scanner.ErrCursor
		}
		cohort[c.Recipient] = c
	}

	seen := make(map[settlement.Key]bool, len(events))
	for _, e := range events {
		key, err := eventKey(e, cohort[e.Recipient], end)
		if err != nil || seen[key] {
			return scanner.ErrInvalid
		}
		seen[key] = true
	}

	cxn, err := s.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer cxn.Close()
	tx, err := cxn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ordered := append([]scanner.Cursor(nil), cs...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Recipient < ordered[j].Recipient })
	type watched struct {
		project string
		at      uint64
	}
	watches := make(map[string]watched, len(cs))
	for _, c := range ordered {
		var w watched
		err = tx.QueryRowContext(ctx, `SELECT project_id,block_time FROM huetix_m0.usdc_scan_cursors
		  WHERE (recipient,height,block_hash)=($1,$2,$3) AND NOT incident FOR UPDATE`, c.Recipient, c.Height, c.Hash).Scan(&w.project, &w.at)
		if errors.Is(err, sql.ErrNoRows) {
			return scanner.ErrStale
		}
		if err != nil {
			return err
		}
		if end.Time < w.at {
			return scanner.ErrInvalid
		}
		watches[c.Recipient] = w
	}

	for _, e := range events {
		w := watches[e.Recipient]
		if e.BlockTime < w.at {
			return scanner.ErrInvalid
		}
		prior, err := stage(ctx, tx, w.project, e)
		if err != nil {
			return err
		}
		if prior.recipient == "" {
			continue
		}
		if !established {
			return scanner.ErrAdmissionContradiction
		}
		e.Topics = slices.Clone(e.Topics)
		proof := &conflictProof{expected: cohort[e.Recipient], project: w.project, event: e, origin: prior}
		// Publish the local fence while the candidate comparison still holds
		// its cursor locks. A concurrent consumer rechecks it under the
		// cursor lock and again at its commit boundary.
		s.Fence.remember(proof)
		// Roll back every new observation and release all cursor locks
		// before acquiring the union in canonical order. The prior recipient
		// can belong to a different height cohort than this range.
		if err := tx.Rollback(); err != nil {
			return &PendingCanonicalConflict{proof: proof, cause: err}
		}
		if err := cxn.Close(); err != nil {
			return &PendingCanonicalConflict{proof: proof, cause: err}
		}
		return s.reconcile(ctx, proof)
	}

	for _, c := range ordered {
		result, err := tx.ExecContext(ctx, `UPDATE huetix_m0.usdc_scan_cursors
		  SET height=$4,block_hash=$5,block_time=$6,checked=true
		  WHERE (recipient,height,block_hash)=($1,$2,$3) AND NOT incident`, c.Recipient, c.Height, c.Hash, end.Height, end.Hash, end.Time)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return scanner.ErrStale
		}
	}
	if err := finish(cxn, tx); err != nil {
		return err
	}
	for _, e := range events {
		s.Fence.mark(observationKey(e), e.Recipient, end)
	}
	return nil
}

func finish(cxn *sql.Conn, tx *sql.Tx) error {
	if err := tx.Commit(); err != nil {
		// A caller must read the saved cursor/receipt before deciding what to
		// rescan. The connection that lost COMMIT is not reused.
		_ = cxn.Raw(func(any) error { return driver.ErrBadConn })
		return fmt.Errorf("%w: %w", ErrUnknownCommit, err)
	}
	return nil
}

func topicAccount(addr string) string { return "0x" + strings.Repeat("0", 24) + addr[2:] }

func eventKey(e scanner.Event, c scanner.Cursor, end scanner.Header) (settlement.Key, error) {
	k := settlement.Key{ChainID: e.ChainID, TxHash: e.TxHash, Ordinal: e.Ordinal}
	if _, err := k.ID(); err != nil || e.Contract != Contract || c.Recipient == "" || c.Recipient != e.Recipient || e.BlockHeight <= c.Height ||
		e.BlockHeight > end.Height || e.BlockTime == 0 || e.BlockTime > end.Time ||
		!nonzero(e.BlockHash, 32) || (e.BlockHeight == end.Height && (e.BlockHash != end.Hash || e.BlockTime != end.Time)) ||
		e.TxIndex > math.MaxInt64 || e.GlobalIndex > math.MaxInt64 || !canonical(e.From, 20) ||
		len(e.Topics) != 3 || e.Topics[0] != scanner.Transfer || e.Topics[1] != topicAccount(e.From) ||
		e.Topics[2] != topicAccount(c.Recipient) || !canonical(e.Data, 32) {
		return settlement.Key{}, scanner.ErrInvalid
	}
	n, ok := new(big.Int).SetString(e.Data[2:], 16)
	if !ok || n.String() != e.RawAmount {
		return settlement.Key{}, scanner.ErrInvalid
	}
	return k, nil
}

// conflictOrigin identifies existing immutable evidence, not an incident
// inferred from a SQL error. A foreign shared key is never mutated.
type conflictOrigin struct {
	recipient, project, foreignContract string
}

func observationArgs(project string, e scanner.Event) ([]any, error) {
	id, _ := (settlement.Key{ChainID: e.ChainID, TxHash: e.TxHash, Ordinal: e.Ordinal}).ID()
	topics, err := json.Marshal(e.Topics)
	if err != nil {
		return nil, err
	}
	return []any{e.ChainID, e.TxHash, e.Ordinal, id, e.Contract, string(topics), e.Data, e.From, e.Recipient, project,
		e.RawAmount, e.BlockHash, e.BlockHeight, e.BlockTime, e.TxIndex, e.GlobalIndex}, nil
}

func sharedContract(ctx context.Context, tx *sql.Tx, args []any) (string, error) {
	var rail string
	err := tx.QueryRowContext(ctx, `SELECT coalesce((SELECT contract FROM huetix_m0.inbox
	  WHERE (chain_id,tx_hash,ordinal)=($1,$2,$3)), '')`, args[:3]...).Scan(&rail)
	return rail, err
}

// A staged row's payload and owner are immutable for the runtime role.
// Probe it without a row lock in the ordinary range; the incident transaction
// rechecks and locks it only after both affected cursors are locked.
func stagedEvidence(ctx context.Context, tx *sql.Tx, args []any, lock bool) (prior conflictOrigin, same, incident bool, err error) {
	q := `SELECT recipient,project_id,incident,
	  (event_id,contract,topics,data,sender,recipient,project_id,raw_amount,block_hash,block_height,block_time,tx_index,global_index)=
	  ($4,$5,$6::jsonb,$7,$8,$9,$10,$11::numeric,$12,$13,$14,$15,$16)
	  FROM huetix_m0.usdc_inbox WHERE (chain_id,tx_hash,ordinal)=($1,$2,$3)`
	if lock {
		q += " FOR UPDATE"
	}
	err = tx.QueryRowContext(ctx, q, args...).Scan(&prior.recipient, &prior.project, &incident, &same)
	return
}

func stage(ctx context.Context, tx *sql.Tx, project string, e scanner.Event) (conflictOrigin, error) {
	args, err := observationArgs(project, e)
	if err != nil {
		return conflictOrigin{}, err
	}
	rail, err := sharedContract(ctx, tx, args)
	if err != nil {
		return conflictOrigin{}, err
	}
	if rail == "" {
		result, err := tx.ExecContext(ctx, `INSERT INTO huetix_m0.usdc_inbox
		  (chain_id,tx_hash,ordinal,event_id,contract,topics,data,sender,recipient,project_id,raw_amount,block_hash,block_height,block_time,tx_index,global_index)
		  VALUES ($1,$2,$3,$4,$5,$6::jsonb,$7,$8,$9,$10,$11::numeric,$12,$13,$14,$15,$16)
		  ON CONFLICT(chain_id,tx_hash,ordinal) DO NOTHING`, args...)
		if err != nil {
			return conflictOrigin{}, err
		}
		if n, err := result.RowsAffected(); err != nil || n == 1 {
			return conflictOrigin{}, err
		}
	}
	prior, same, disputed, err := stagedEvidence(ctx, tx, args, false)
	if rail != "" && rail != Contract {
		if errors.Is(err, sql.ErrNoRows) {
			// The independent canonical rail holds the key; no old USDC
			// watch can be inferred when no staged USDC row exists.
			prior, err = conflictOrigin{recipient: e.Recipient, project: project}, nil
		}
		prior.foreignContract = rail
		return prior, err
	}
	if err != nil {
		return conflictOrigin{}, err
	}
	if same {
		if disputed {
			return conflictOrigin{}, scanner.ErrStale
		}
		return conflictOrigin{}, nil
	}
	return prior, nil
}

const usdcConflictAttempts = 3

// persistConflict retries only independently identified contradictory evidence.
// An unavailable DB, unknown acknowledgement, or stale anchor alone never
// creates a hold. The second transaction is safe to replay after lost COMMIT.
func (s Store) persistConflict(ctx context.Context, expected scanner.Cursor, project string, e scanner.Event, prior conflictOrigin) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	args, err := observationArgs(project, e)
	if err != nil {
		return err
	}
	for range usdcConflictAttempts {
		err = s.commitConflict(ctx, expected, project, e, prior, args)
		if err == nil {
			return scanner.ErrFinality
		}
		if ctx.Err() != nil || !retryUSDCConflict(err) {
			return err
		}
	}
	return err
}

func retryUSDCConflict(err error) bool {
	if errors.Is(err, ErrUnknownCommit) || errors.Is(err, driver.ErrBadConn) {
		return true
	}
	var code interface{ SQLState() string }
	if !errors.As(err, &code) {
		return false
	}
	switch code.SQLState() {
	case "40001", "40P01", "55P03":
		return true
	}
	return strings.HasPrefix(code.SQLState(), "08")
}

func (s Store) commitConflict(ctx context.Context, expected scanner.Cursor, project string, e scanner.Event, prior conflictOrigin, args []any) error {
	cxn, err := s.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer cxn.Close()
	tx, err := cxn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SET LOCAL lock_timeout = '1200ms'"); err != nil {
		return err
	}
	scopes := []string{e.Recipient}
	if prior.recipient != e.Recipient {
		scopes = append(scopes, prior.recipient)
	}
	sort.Strings(scopes)
	for _, address := range scopes {
		var owner, hash string
		var height uint64
		err = tx.QueryRowContext(ctx, `SELECT project_id,height,block_hash FROM huetix_m0.usdc_scan_cursors
		  WHERE recipient=$1 FOR UPDATE`, address).Scan(&owner, &height, &hash)
		if errors.Is(err, sql.ErrNoRows) {
			return scanner.ErrStale
		}
		if err != nil {
			return err
		}
		if (address == e.Recipient && (owner != project || height != expected.Height || hash != expected.Hash)) ||
			(address == prior.recipient && owner != prior.project) {
			return scanner.ErrStale
		}
	}
	if prior.foreignContract != "" {
		rail, err := sharedContract(ctx, tx, args)
		if err != nil {
			return err
		}
		if rail != prior.foreignContract || rail == Contract {
			return scanner.ErrStale
		}
	}
	seen, same, _, err := stagedEvidence(ctx, tx, args, true)
	if errors.Is(err, sql.ErrNoRows) {
		if prior.foreignContract == "" || prior.recipient != e.Recipient {
			return scanner.ErrStale
		}
	} else if err != nil {
		return err
	} else if seen.recipient != prior.recipient || seen.project != prior.project || (same && prior.foreignContract == "") {
		return scanner.ErrStale
	}
	if err := holdConflict(ctx, tx, e, prior.recipient); err != nil {
		return err
	}
	return finish(cxn, tx)
}

func holdConflict(ctx context.Context, tx *sql.Tx, e scanner.Event, prior string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE huetix_m0.usdc_inbox u SET incident=true
	  WHERE (u.chain_id,u.tx_hash,u.ordinal)=($1,$2,$3) AND u.recipient IN ($4,$5) AND NOT u.incident
	  AND NOT EXISTS(SELECT FROM huetix_m0.settlement_results r JOIN huetix_m0.inbox i USING(chain_id,tx_hash,ordinal)
	    WHERE (r.chain_id,r.tx_hash,r.ordinal)=(u.chain_id,u.tx_hash,u.ordinal) AND i.contract=$6)`,
		e.ChainID, e.TxHash, e.Ordinal, e.Recipient, prior, Contract); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO huetix_m0.usdc_scan_incidents(recipient,cursor_height,kind,tx_hash,ordinal)
	  SELECT recipient,height,'canonical_key_conflict',$3,$4 FROM huetix_m0.usdc_scan_cursors WHERE recipient IN ($1,$2)
	  ON CONFLICT DO NOTHING`, e.Recipient, prior, e.TxHash, e.Ordinal); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE huetix_m0.usdc_scan_cursors SET incident=true WHERE recipient IN ($1,$2) AND NOT incident`, e.Recipient, prior)
	return err
}
