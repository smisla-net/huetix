package utxo

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/btcsource"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/ltcsource"
)

var ErrChain = errors.New("block verification unavailable")
var ErrIncident = errors.New("reorg requires manual review")

type frontier struct {
	height   uint64
	hash     string
	incident bool
}

func (r *Rail) current(ctx context.Context) (frontier, error) {
	var f frontier
	err := r.db.QueryRowContext(ctx, `SELECT height,hash,incident FROM huetix_utxo.cursor WHERE network=$1`, r.network).Scan(&f.height, &f.hash, &f.incident)
	if errors.Is(err, sql.ErrNoRows) {
		return frontier{}, nil
	}
	if err != nil {
		return frontier{}, ErrStorage
	}
	if f.incident {
		return f, ErrIncident
	}
	return f, nil
}

// Step advances by at most one block. A cursor is healthy only after checking
// the current tip. All external reads occur before the short SQL transaction.
func (r *Rail) Step(ctx context.Context) (bool, error) {
	more, err := r.step(ctx)
	// Keep the exact sentinel for callers of Step. Only the scanner's
	// reporting callback needs a breakdown of verification failures.
	if failure, ok := err.(scanFailure); ok {
		return more, failure.sentinel
	}
	return more, err
}

func (r *Rail) step(ctx context.Context) (bool, error) {
	var tip scanTip
	return r.scanStep(ctx, &tip)
}

type scanTip uint8

const (
	noScanTip scanTip = iota
	healthyPublicTip
	retryablePublicPoll
)

func (r *Rail) scanStep(ctx context.Context, tip *scanTip) (more bool, err error) {
	source := r.source
	if source == nil {
		return false, scanFailure{ErrChain, "source_missing"}
	}
	var publicPair bool
	if managed, ok := source.(interface {
		Acquire(context.Context) (Source, func(error), error)
	}); ok {
		var done func(error)
		var acquireErr error
		source, done, acquireErr = managed.Acquire(ctx)
		if acquireErr != nil {
			return false, rejectedRead("position", acquireErr)
		}
		defer func() { done(err) }()
		if pinned, ok := source.(interface{ ScanPublicPair() bool }); ok {
			publicPair = r.Automatic() && pinned.ScanPublicPair()
		}
	}
	f, e := r.current(ctx)
	if e != nil {
		return false, e
	}
	defer func() {
		if err != nil && f.hash != "" {
			// Fail closed as soon as a poll fails. A bounded freshness window also
			// covers a crashed worker or an unavailable database.
			clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			_, _ = r.db.ExecContext(clean, `UPDATE huetix_utxo.cursor SET checked_at=NULL WHERE network=$1 AND height=$2 AND hash=$3 AND checked_at IS NOT NULL`, r.network, f.height, f.hash)
		}
	}()
	pos, e := source.Position(ctx)
	if e != nil || pos.Network != r.network || pos.InitialDownload || pos.HeaderHeight != pos.TipHeight || pos.TipHeight < 1 || !hashRE.MatchString(pos.TipHash) {
		if publicPair && f.hash != "" && ctx.Err() == nil &&
			(errors.Is(e, btcsource.ErrChainChanged) || errors.Is(e, ltcsource.ErrChainChanged) ||
				errors.Is(e, btcsource.ErrPublicDisconnected)) {
			*tip = retryablePublicPoll
		}
		return false, rejectedRead("position", e)
	}
	if f.hash == "" {
		b, e := source.ReadBlock(ctx, pos.TipHeight)
		if e != nil || b.Network != r.network || b.Hash != pos.TipHash || b.Height != pos.TipHeight || !r.freshBlock(b) {
			return false, rejectedRead("bootstrap", e)
		}
		err := r.bootstrap(ctx, b)
		*tip = publicScanTip(publicPair && err == nil)
		return false, err
	}
	// A lagging provider alone never erases already observed history.
	if pos.TipHeight < f.height {
		var earlier string
		err := r.db.QueryRowContext(ctx, `SELECT hash FROM huetix_utxo.blocks WHERE network=$1 AND height=$2`, r.network, pos.TipHeight).Scan(&earlier)
		if err == nil && earlier != pos.TipHash {
			return true, r.rewind(ctx, f)
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, scanFailure{ErrChain, "history_storage"}
		}
		return false, scanFailure{ErrChain, "position_behind"}
	}
	hash := pos.TipHash
	if pos.TipHeight > f.height {
		hash, e = source.HashAt(ctx, f.height)
		if e != nil || !hashRE.MatchString(hash) {
			return false, rejectedRead("checkpoint", e)
		}
	}
	if hash != f.hash {
		return true, r.rewind(ctx, f)
	}
	if pos.TipHeight == f.height {
		ready, err := r.commit(ctx, f, nil, true)
		*tip = publicScanTip(publicPair && ready)
		return false, err
	}
	b, e := source.ReadBlock(ctx, f.height+1)
	if e != nil || b.Height != f.height+1 || b.Network != r.network || !hashRE.MatchString(b.Hash) || b.ParentHash != f.hash ||
		b.Time == 0 || b.Time > 4294967295 || (b.Height == pos.TipHeight && b.Hash != pos.TipHash) {
		if publicPair && ctx.Err() == nil && errors.Is(e, btcsource.ErrPublicRawDisconnected) {
			*tip = retryablePublicPoll
		}
		return false, rejectedRead("block", e)
	}
	// Recheck the active hash immediately before the durable transition.
	if h, e := source.HashAt(ctx, b.Height); e != nil || h != b.Hash {
		return false, rejectedRead("recheck", e)
	}
	atTip := b.Height == pos.TipHeight
	ready, err := r.commit(ctx, f, &b, atTip)
	*tip = publicScanTip(publicPair && ready)
	return !atTip, err
}

func publicScanTip(healthy bool) scanTip {
	if healthy {
		return healthyPublicTip
	}
	return noScanTip
}

func (r *Rail) freshBlock(b btcsource.Block) bool {
	if b.Time == 0 || b.Time > 4294967295 {
		return false
	}
	age := time.Since(time.Unix(int64(b.Time), 0))
	return age >= -2*time.Hour && age < 3*time.Hour
}

func (r *Rail) bootstrap(ctx context.Context, b btcsource.Block) error {
	tx, e := r.db.BeginTx(ctx, nil)
	if e != nil {
		return ErrStorage
	}
	defer tx.Rollback()
	// Missing checkpoints on a restored installation are not a fresh install.
	var fresh bool
	if tx.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT FROM huetix_utxo.invoices WHERE network=$1)
 AND NOT EXISTS(SELECT FROM huetix_utxo.blocks WHERE network=$1)`, r.network).Scan(&fresh) != nil {
		// No proof that history exists. Keep startup closed but distinguish
		// this failed query from the positive history check below.
		return scanFailure{ErrIncident, "bootstrap_storage"}
	}
	if !fresh {
		return ErrIncident
	}
	if _, e = tx.ExecContext(ctx, `INSERT INTO huetix_utxo.blocks(network,height,hash,block_time) VALUES($1,$2,$3,$4)`, r.network, b.Height, b.Hash, time.Unix(int64(b.Time), 0)); e != nil {
		return ErrStorage
	}
	if _, e = tx.ExecContext(ctx, `INSERT INTO huetix_utxo.cursor(network,height,hash,checked_at) VALUES($1,$2,$3,clock_timestamp())`, r.network, b.Height, b.Hash); e != nil || tx.Commit() != nil {
		return ErrStorage
	}
	return nil
}
func (r *Rail) locked(ctx context.Context, f frontier) (*sql.Tx, error) {
	tx, e := r.db.BeginTx(ctx, nil)
	if e != nil {
		return nil, ErrStorage
	}
	var found bool
	if tx.QueryRowContext(ctx, `SELECT true FROM huetix_utxo.cursor WHERE network=$1 AND height=$2 AND hash=$3 AND NOT incident FOR UPDATE`, r.network, f.height, f.hash).Scan(&found) != nil {
		tx.Rollback()
		return nil, ErrStorage
	}
	return tx, nil
}
func (r *Rail) rewind(ctx context.Context, f frontier) error {
	tx, e := r.locked(ctx, f)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	var blocked bool
	err := tx.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT FROM huetix_utxo.blocks WHERE network=$1 AND height=$2::bigint-1)
 OR EXISTS(SELECT FROM huetix_utxo.observations v JOIN huetix_utxo.callback_outbox o USING(network,txid,vout)
 JOIN huetix_utxo.invoices i ON i.trade_id=v.trade_id
 WHERE v.network=$1 AND v.height+i.depth-1>=$2)`, r.network, f.height).Scan(&blocked)
	if err != nil {
		return ErrStorage
	}
	if blocked {
		if _, e = tx.ExecContext(ctx, `UPDATE huetix_utxo.cursor SET incident=true, checked_at=NULL WHERE network=$1`, r.network); e != nil || tx.Commit() != nil {
			return ErrStorage
		}
		return ErrIncident
	}
	if _, e = tx.ExecContext(ctx, `INSERT INTO huetix_utxo.orphaned SELECT trade_id FROM huetix_utxo.observations WHERE network=$1 AND height=$2 ON CONFLICT DO NOTHING`, r.network, f.height); e != nil {
		return ErrStorage
	}
	if _, e = tx.ExecContext(ctx, `DELETE FROM huetix_utxo.blocks WHERE network=$1 AND height=$2`, r.network, f.height); e != nil {
		return ErrStorage
	}
	if _, e = tx.ExecContext(ctx, `UPDATE huetix_utxo.cursor c SET height=b.height,hash=b.hash,checked_at=NULL
 FROM huetix_utxo.blocks b WHERE c.network=$1 AND b.network=c.network AND b.height=c.height-1`, r.network); e != nil || tx.Commit() != nil {
		return ErrStorage
	}
	return nil
}
func (r *Rail) commit(ctx context.Context, f frontier, b *btcsource.Block, tip bool) (bool, error) {
	tx, e := r.locked(ctx, f)
	if e != nil {
		return false, e
	}
	defer tx.Rollback()
	if b != nil {
		if _, e = tx.ExecContext(ctx, `INSERT INTO huetix_utxo.blocks(network,height,hash,block_time) VALUES($1,$2,$3,$4)`, r.network, b.Height, b.Hash, time.Unix(int64(b.Time), 0)); e != nil {
			return false, ErrStorage
		}
		if e = r.observe(ctx, tx, *b); e != nil {
			return false, e
		}
		f.height, f.hash = b.Height, b.Hash
	}
	var ready bool
	if tx.QueryRowContext(ctx, `UPDATE huetix_utxo.cursor c SET height=b.height,hash=b.hash,checked_at=
 CASE WHEN $4 AND b.block_time BETWEEN clock_timestamp()-interval '3 hours' AND clock_timestamp()+interval '2 hours' THEN clock_timestamp() END
 FROM huetix_utxo.blocks b WHERE c.network=$1 AND b.network=c.network AND b.height=$2 AND b.hash=$3 RETURNING c.checked_at IS NOT NULL`, r.network, f.height, f.hash, tip).Scan(&ready) != nil {
		return false, ErrStorage
	}
	// Hold credit while catching up. The same block range may reveal a
	// second matching output, requiring review rather than arbitrary selection.
	if ready {
		if e = r.book(ctx, tx, f.height); e != nil {
			return false, e
		}
	}
	if tx.Commit() != nil {
		return false, ErrStorage
	}
	return ready, nil
}

func (r *Rail) observe(ctx context.Context, tx *sql.Tx, b btcsource.Block) error {
	// Filter by exact script in memory before touching SQL per matched output.
	scripts := map[string]bool{}
	rows, e := tx.QueryContext(ctx, `SELECT script FROM huetix_utxo.receivers WHERE network=$1`, r.network)
	if e != nil {
		return ErrStorage
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if rows.Scan(&s) != nil {
			return ErrStorage
		}
		scripts[s] = true
	}
	if rows.Err() != nil {
		return ErrStorage
	}
	for _, o := range b.Outputs {
		if o.Coinbase || o.Satoshis == 0 || !scripts[o.ScriptPubKey] {
			continue
		}
		if o.Outpoint.Network != r.network || !hashRE.MatchString(o.Outpoint.TxID) {
			return ErrChain
		}
		_, e = tx.ExecContext(ctx, `INSERT INTO huetix_utxo.observations(network,txid,vout,height,hash,trade_id,script,atoms,block_time)
 SELECT network,$2,$3,$4,$5,trade_id,script,atoms,$8 FROM huetix_utxo.invoices
 WHERE network=$1 AND script=$6 AND atoms=$7`, r.network, o.Outpoint.TxID, o.Outpoint.Vout, b.Height, b.Hash, o.ScriptPubKey, o.Satoshis, time.Unix(int64(b.Time), 0))
		if e != nil {
			return ErrStorage
		}
	}
	return nil
}
func (r *Rail) book(ctx context.Context, tx *sql.Tx, height uint64) error {
	rows, e := tx.QueryContext(ctx, `SELECT i.project_id,i.trade_id,i.external_order_id,c.destination,c.version::text,i.price_usd::text,
 i.address,i.network,v.txid,v.vout,i.atoms,c.signing_key,i.script
 FROM huetix_utxo.invoices i JOIN huetix_utxo.observations v USING(trade_id,network,script,atoms)
 JOIN huetix_m0.callback_versions c ON c.project_id=i.project_id AND c.version=i.callback_version
 WHERE i.network=$1 AND v.height>i.after_height AND v.height+i.depth-1<=$2 AND v.height<=i.last_eligible_height AND NOT EXISTS(SELECT FROM huetix_utxo.callback_outbox WHERE trade_id=i.trade_id)
 AND (SELECT count(*) FROM huetix_utxo.observations WHERE trade_id=i.trade_id)=1
 ORDER BY v.height,i.trade_id LIMIT 128`, r.network, height)
	if e != nil {
		return ErrStorage
	}
	defer rows.Close()
	var messages []struct {
		snapshot delivery.UTXOSnapshot
		m        delivery.Message
	}
	for rows.Next() {
		var s delivery.UTXOSnapshot
		var script string
		var key delivery.SigningKey
		if rows.Scan(&s.Project, &s.Trade, &s.External, &s.URL, &s.Version, &s.USD, &s.Address, &s.Network, &s.TxID, &s.Vout, &s.Atoms, &key.Secret, &script) != nil {
			return ErrStorage
		}
		if check, e := r.script(s.Address); e != nil || check != script {
			return ErrStorage
		}
		key.ProjectID, key.Ref, key.Version = s.Project, "project-callback", s.Version
		msg, e := delivery.FreezeUTXO(s, key)
		if e != nil {
			return ErrStorage
		}
		messages = append(messages, struct {
			snapshot delivery.UTXOSnapshot
			m        delivery.Message
		}{s, msg})
	}
	if rows.Err() != nil {
		return ErrStorage
	}
	if e = rows.Close(); e != nil {
		return ErrStorage
	}
	for _, payment := range messages {
		s, m := payment.snapshot, payment.m
		id := s.Network + ":" + s.TxID + ":" + strconv.FormatUint(uint64(s.Vout), 10)
		m, e = delivery.OverlayLinkV2(ctx, tx, m, delivery.LinkV2Payment{
			EventID: id, ExternalID: s.External, Method: r.method, USD: s.USD, RawAmount: strconv.FormatInt(s.Atoms, 10), TxID: s.TxID,
		})
		if e != nil {
			return ErrStorage
		}
		_, e = tx.ExecContext(ctx, `INSERT INTO huetix_utxo.callback_outbox (event_id,network,txid,vout,trade_id,project_id,destination,key_ref,key_version,signed_body)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, id, s.Network, s.TxID, s.Vout, s.Trade, s.Project, m.Destination, m.KeyRef, m.KeyVersion, m.Body)
		if e != nil {
			return ErrStorage
		}
	}
	return nil
}

const (
	earlyPositionRetryDelay    = 15 * time.Second
	earlyPositionRetryInterval = 10 * time.Minute
)

func (r *Rail) Run(ctx context.Context, report func(error)) {
	if r.source == nil {
		return
	}
	var wake <-chan struct{}
	if source, ok := r.source.(interface{ ScanWake() <-chan struct{} }); ok {
		wake = source.ScanWake()
	}
	var nextEarlyRetry time.Time
	var previousPublicTipHealthy bool
	for ctx.Err() == nil {
		step, cancel := context.WithTimeout(ctx, 95*time.Second)
		var tip scanTip
		more, err := r.scanStep(step, &tip)
		cancel()
		pause := time.Minute
		if err != nil {
			if report != nil {
				report(err)
			}
			if previousPublicTipHealthy && tip == retryablePublicPoll && !time.Now().Add(earlyPositionRetryDelay).Before(nextEarlyRetry) {
				pause = earlyPositionRetryDelay
			}
		} else if more {
			pause = time.Second
		}
		if strings.HasSuffix(r.network, ":regtest") {
			pause = time.Second
		}
		previousPublicTipHealthy = err == nil && tip == healthyPublicTip
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
		case <-timer.C:
			if pause == earlyPositionRetryDelay {
				nextEarlyRetry = time.Now().Add(earlyPositionRetryInterval)
			}
		case <-wake:
			previousPublicTipHealthy = false
		}
		timer.Stop()
	}
}
