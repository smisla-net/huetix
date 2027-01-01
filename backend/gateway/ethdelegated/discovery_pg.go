package ethdelegated

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

var (
	ErrDiscoveryStale         = errors.New("delegated discovery cursor changed")
	ErrDiscoveryHeld          = errors.New("delegated discovery enrollment held")
	ErrDiscoveryBacklog       = errors.New("delegated proof backlog limit")
	ErrDiscoveryUnknownCommit = errors.New("delegated discovery commit not confirmed")
)

const (
	// Bound in-memory observations and DB work separately from Eth RPC body
	// limits. Callers can split a range after ErrRangeLimit; never skip it.
	maxDiscoveryObservations = 1024
	maxDiscoveryPending      = 1024
	maxDiscoverySQLTime      = 12 * time.Second
)

type PGDiscoveryStore struct {
	db         *sql.DB
	maxPending int
}

func NewPGDiscoveryStore(db *sql.DB, maxPending int) (*PGDiscoveryStore, error) {
	if db == nil || maxPending <= 0 || maxPending > maxDiscoveryPending {
		return nil, ethsource.ErrInvalid
	}
	return &PGDiscoveryStore{db: db, maxPending: maxPending}, nil
}

type DiscoveryCommit struct {
	End                       ethsource.Header
	Queued, Known             int
	Unmatched, Unsupported    int
	Replayed, RecoveredCommit bool
}

type stagedFact struct {
	event                        ethnative.Event
	enrollment, project, tradeID string
	final                        ethsource.Header
}

func (f stagedFact) args() []any {
	e := f.event
	return []any{e.TxHash, f.enrollment, f.tradeID, f.project, e.From, e.To, e.Raw,
		e.Height, e.Time, e.BlockHash, e.TxIndex, e.Type, e.GasLimit, f.final.Height, f.final.Hash, f.final.Time}
}

const lockDiscoveryWatch = `
SELECT w.cursor_height,w.cursor_hash,w.cursor_time,w.held,e.project_id,e.recipient_hex
 FROM huetix_m0.eth_delegated_watch w JOIN huetix_m0.eth_delegated_enrollment e USING(enrollment_id)
 WHERE w.enrollment_id=$1 FOR UPDATE OF w
`

const matchDiscoveryOrder = `
SELECT o.trade_id FROM huetix_m0.eth_delegated_order d
 JOIN huetix_m0.orders o ON o.trade_id=d.trade_id
 WHERE (d.enrollment_id,d.project_id,d.recipient_hex,d.raw)=($1,$2,$3,$4::text::numeric)
 AND o.eth_start_height<$5 AND extract(epoch FROM o.created_at)<=$6::bigint AND $6::bigint<extract(epoch FROM o.expires_at)
 ORDER BY o.trade_id LIMIT 2
`

const stageDiscoveryFact = `
WITH inserted AS (
 INSERT INTO huetix_m0.eth_delegated_fact
 (tx_id,enrollment_id,trade_id,project_id,sender,recipient_hex,raw,block_number,block_time,block_hash,tx_index,tx_type,gas_limit,finalized_height,finalized_hash,finalized_time)
 VALUES($1,$2,$3,$4,$5,$6,$7::text::numeric,$8,$9,$10,$11,$12,$13,$14,$15,$16)
 ON CONFLICT(tx_id) DO NOTHING RETURNING tx_id
)
INSERT INTO huetix_m0.eth_delegated_job(tx_id) SELECT tx_id FROM inserted
`

const exactDiscoveryFact = `
SELECT EXISTS(
 SELECT 1 FROM huetix_m0.eth_delegated_fact f JOIN huetix_m0.eth_delegated_job j USING(tx_id)
 WHERE f.tx_id=$1 AND
 (f.enrollment_id,f.trade_id,f.project_id,f.sender,f.recipient_hex,f.raw,f.block_number,f.block_time,f.block_hash,f.tx_index,f.tx_type,f.gas_limit,
 f.finalized_height,f.finalized_hash,f.finalized_time)=($2,$3,$4,$5,$6,$7::text::numeric,$8,$9,$10,$11,$12,$13,$14,$15,$16)
)
`

const advanceDiscoveryWatch = `
UPDATE huetix_m0.eth_delegated_watch SET cursor_height=$2,cursor_hash=$3,cursor_time=$4,checked_at=clock_timestamp()
 WHERE enrollment_id=$1 AND NOT held AND (cursor_height,cursor_hash,cursor_time)=($5,$6,$7)
`

// CommitRange accepts only a successful result from the trusted, canonical
// DiscoverDelegated call for exactly this enrollment's recipient. It does not
// fetch rpc, read wall-clock expiry, or consider unproved events Paid.
// Delegated Create must take this same watch lock and freeze an invoice
// start height at or above the watch cursor; otherwise a new order could look
// eligible in a range already committed as unmatched.
func (s *PGDiscoveryStore) CommitRange(ctx context.Context, enrollment string, anchor, final ethsource.Header, result ethnative.DelegatedDiscovery) (DiscoveryCommit, error) {
	if s == nil || s.db == nil || !discoveryIdentifier(enrollment) {
		return DiscoveryCommit{}, ethsource.ErrInvalid
	}
	if err := validateDiscoveryRange(anchor, final, result); err != nil {
		return DiscoveryCommit{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, maxDiscoverySQLTime)
	defer cancel()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return DiscoveryCommit{}, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return DiscoveryCommit{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SET LOCAL lock_timeout='1s'; SET LOCAL statement_timeout='3s'"); err != nil {
		return DiscoveryCommit{}, err
	}

	var current ethsource.Header
	var held bool
	var project, recipient string
	err = tx.QueryRowContext(ctx, lockDiscoveryWatch, enrollment).Scan(&current.Height, &current.Hash, &current.Time, &held, &project, &recipient)
	if errors.Is(err, sql.ErrNoRows) {
		return DiscoveryCommit{}, ErrDiscoveryStale
	}
	if err != nil {
		return DiscoveryCommit{}, err
	}
	if held {
		return DiscoveryCommit{}, ErrDiscoveryHeld
	}
	if current != anchor && current != result.End {
		return DiscoveryCommit{}, ErrDiscoveryStale
	}
	for _, e := range result.Unsupported {
		if e.To != recipient {
			return DiscoveryCommit{}, ethsource.ErrEvidence
		}
	}
	facts, unmatched, err := scopeDiscoveryFacts(ctx, tx, result.Candidates, enrollment, project, recipient, final)
	if err != nil {
		return DiscoveryCommit{}, err
	}
	out := DiscoveryCommit{End: result.End, Unmatched: unmatched, Unsupported: len(result.Unsupported)}
	if current == result.End {
		// Confirm a replay using every immutable staged fact and the exact
		// count; an empty RPC result is not proof that a prior nonempty range
		// can be replayed as empty.
		if err := verifyDiscoveryFacts(ctx, tx, enrollment, anchor, result.End, facts); err != nil {
			return DiscoveryCommit{}, err
		}
		out.Known, out.Replayed = len(facts), true
		return out, nil // read-only; defer Rollback releases the scoped lock
	}

	for _, fact := range facts {
		r, err := tx.ExecContext(ctx, stageDiscoveryFact, fact.args()...)
		if err != nil {
			return DiscoveryCommit{}, err
		}
		n, err := r.RowsAffected()
		if err != nil {
			return DiscoveryCommit{}, err
		}
		switch n {
		case 0:
			if err := verifyDiscoveryFact(ctx, tx, fact); err != nil {
				return DiscoveryCommit{}, err
			}
			out.Known++
		case 1:
			out.Queued++
		default:
			return DiscoveryCommit{}, ethsource.ErrEvidence
		}
	}

	if out.Queued > 0 {
		// Count only pending work for this enrollment, at most cap+1. Creating
		// beyond the cap rolls this transaction back, including the cursor;
		// other enrollments can advance and no previously issued order is lost.
		var pending int
		err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (
 SELECT 1 FROM huetix_m0.eth_delegated_order d
 JOIN huetix_m0.eth_delegated_fact f USING(trade_id)
 JOIN huetix_m0.eth_delegated_job j USING(tx_id)
 WHERE d.enrollment_id=$1 AND j.state IN ('due','leased') LIMIT $2) c`, enrollment, s.maxPending+1).Scan(&pending)
		if err != nil {
			return DiscoveryCommit{}, err
		}
		if pending > s.maxPending {
			return DiscoveryCommit{}, ErrDiscoveryBacklog
		}
	}
	r, err := tx.ExecContext(ctx, advanceDiscoveryWatch, enrollment, result.End.Height, result.End.Hash, result.End.Time, anchor.Height, anchor.Hash, anchor.Time)
	if err != nil {
		return DiscoveryCommit{}, err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return DiscoveryCommit{}, err
	}
	if n != 1 {
		return DiscoveryCommit{}, ErrDiscoveryStale
	}
	if err := tx.Commit(); err != nil {
		// Never trust an in-memory end after an ambiguous acknowledgement.
		// Discard this physical connection first. Only fresh exact durable
		// evidence (in one repeatable-read snapshot) can recover success.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
		if s.readBackDiscovery(ctx, enrollment, anchor, result.End, facts) != nil {
			return DiscoveryCommit{}, ErrDiscoveryUnknownCommit
		}
		out.RecoveredCommit = true
	}
	return out, nil
}

func scopeDiscoveryFacts(ctx context.Context, tx *sql.Tx, candidates []ethnative.Event, enrollment, project, recipient string, final ethsource.Header) ([]stagedFact, int, error) {
	facts := make([]stagedFact, 0, len(candidates))
	unmatched := 0
	for _, e := range candidates {
		if e.To != recipient {
			return nil, 0, ethsource.ErrEvidence
		}
		m, err := findDiscoveryOrder(ctx, tx, enrollment, project, e)
		if err != nil {
			return nil, 0, err
		}
		if m == "" {
			unmatched++
			continue
		}
		facts = append(facts, stagedFact{e, enrollment, project, m, final})
	}
	return facts, unmatched, nil
}

func findDiscoveryOrder(ctx context.Context, tx *sql.Tx, enrollment, project string, event ethnative.Event) (string, error) {
	rows, err := tx.QueryContext(ctx, matchDiscoveryOrder, enrollment, project, event.To, event.Raw, event.Height, event.Time)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var trade string
	for rows.Next() {
		if trade != "" {
			return "", ethsource.ErrEvidence // ambiguous exact order; do not advance
		}
		if err := rows.Scan(&trade); err != nil {
			return "", err
		}
		if trade == "" {
			return "", ethsource.ErrEvidence
		}
	}
	return trade, rows.Err()
}

func verifyDiscoveryFact(ctx context.Context, tx *sql.Tx, fact stagedFact) error {
	var exact bool
	if err := tx.QueryRowContext(ctx, exactDiscoveryFact, fact.args()...).Scan(&exact); err != nil {
		return err
	}
	if !exact {
		return ethsource.ErrEvidence
	}
	return nil
}

func verifyDiscoveryFacts(ctx context.Context, tx *sql.Tx, enrollment string, anchor, end ethsource.Header, facts []stagedFact) error {
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (
 SELECT 1 FROM huetix_m0.eth_delegated_order d JOIN huetix_m0.eth_delegated_fact f USING(trade_id)
 WHERE d.enrollment_id=$1 AND f.block_number>$2 AND f.block_number<=$3 LIMIT $4) c`, enrollment, anchor.Height, end.Height, len(facts)+1).Scan(&count); err != nil {
		return err
	}
	if count != len(facts) {
		return ethsource.ErrEvidence
	}
	for _, f := range facts {
		if err := verifyDiscoveryFact(ctx, tx, f); err != nil {
			return err
		}
	}
	return nil
}

func (s *PGDiscoveryStore) readBackDiscovery(ctx context.Context, enrollment string, anchor, end ethsource.Header, facts []stagedFact) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var got ethsource.Header
	var held bool
	err = tx.QueryRowContext(ctx, `SELECT cursor_height,cursor_hash,cursor_time,held FROM huetix_m0.eth_delegated_watch WHERE enrollment_id=$1`, enrollment).
		Scan(&got.Height, &got.Hash, &got.Time, &held)
	if err != nil {
		return err
	}
	if got != end || held {
		return ErrDiscoveryStale
	}
	return verifyDiscoveryFacts(ctx, tx, enrollment, anchor, end, facts)
}

func validateDiscoveryRange(anchor, final ethsource.Header, r ethnative.DelegatedDiscovery) error {
	end := r.End
	if !discoveryHeader(anchor) || !discoveryHeader(final) || !discoveryHeader(end) || end.Height <= anchor.Height ||
		end.Height-anchor.Height > ethnative.MaxBatch || end.Time <= anchor.Time || end.Hash == anchor.Hash ||
		end.Height > final.Height || (end.Height == final.Height && end != final) ||
		(end.Height < final.Height && (end.Time >= final.Time || end.Hash == final.Hash)) {
		return ethsource.ErrEvidence
	}
	if len(r.Candidates) > maxDiscoveryObservations || len(r.Unsupported) > maxDiscoveryObservations-len(r.Candidates) {
		return ethsource.ErrRangeLimit
	}

	all := make([]ethnative.Event, 0, len(r.Candidates)+len(r.Unsupported))
	for _, e := range r.Candidates {
		if e.Disposition != "" || e.Reason != "" || e.From == e.To || e.Type < 0 || e.Type > 2 || e.GasLimit < 21000 || e.GasLimit > 100000 {
			return ethsource.ErrEvidence
		}
		all = append(all, e)
	}
	for _, e := range r.Unsupported {
		if e.Disposition != ethnative.Unsupported || !discoveryIdentifier(e.Reason) {
			return ethsource.ErrEvidence
		}
		all = append(all, e)
	}
	slices.SortFunc(all, func(a, b ethnative.Event) int {
		if a.Height != b.Height {
			return cmp.Compare(a.Height, b.Height)
		}
		return cmp.Compare(a.TxIndex, b.TxIndex)
	})
	seen := make(map[string]bool, len(all))
	heights := map[string]int64{anchor.Hash: anchor.Height, end.Hash: end.Height, final.Hash: final.Height}
	last := ethnative.Event{Height: anchor.Height, Time: anchor.Time, TxIndex: -1}
	for _, e := range all {
		if !discoveryHex(e.TxHash, 32) || !discoveryHex(e.BlockHash, 32) || !discoveryHex(e.To, 20) || !discoveryHex(e.From, 20) ||
			!discoveryAmount(e.Raw) || e.Height <= anchor.Height || e.Height > end.Height ||
			e.Time <= anchor.Time || (e.Height == end.Height && (e.BlockHash != end.Hash || e.Time != end.Time)) ||
			(e.Height < end.Height && e.Time >= end.Time) || e.TxIndex < 0 || e.GasUsed != 0 || seen[e.TxHash] {
			return ethsource.ErrEvidence
		}
		if h, ok := heights[e.BlockHash]; ok && h != e.Height {
			return ethsource.ErrEvidence
		}
		if e.Height == last.Height {
			if e.BlockHash != last.BlockHash || e.Time != last.Time || e.TxIndex <= last.TxIndex {
				return ethsource.ErrEvidence
			}
		} else if e.Time <= last.Time {
			return ethsource.ErrEvidence
		}
		seen[e.TxHash] = true
		heights[e.BlockHash] = e.Height
		last = e
	}
	return nil
}

func discoveryHeader(h ethsource.Header) bool {
	return h.Height > 0 && h.Time > 0 && discoveryHex(h.Hash, 32)
}

func discoveryHex(s string, size int) bool {
	if len(s) != 2+2*size || !strings.HasPrefix(s, "0x") || strings.ToLower(s) != s || s[2:] == strings.Repeat("0", 2*size) {
		return false
	}
	_, err := hex.DecodeString(s[2:])
	return err == nil
}

func discoveryIdentifier(s string) bool {
	if len(s) == 0 || len(s) > 96 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

func discoveryAmount(s string) bool {
	if len(s) == 0 || len(s) > 78 {
		return false
	}
	n, ok := new(big.Int).SetString(s, 10)
	return ok && n.Sign() > 0 && n.BitLen() <= 256 && n.String() == s
}
