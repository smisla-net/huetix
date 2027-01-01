package settlement

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"strconv"
	"time"
)

// SchemaSQL is installed by the one runtime migration owner after issuance
// and scanner schemas. No grant, physical host/session pin, or order rewrite.
const SchemaSQL = `
CREATE TABLE IF NOT EXISTS huetix_m0.payment_effects (
 event_id text NOT NULL PRIMARY KEY,
 chain_id bigint NOT NULL, tx_hash text NOT NULL, ordinal bigint NOT NULL,
 project_id text NOT NULL, trade_id text NOT NULL UNIQUE REFERENCES huetix_m0.orders(trade_id),
 UNIQUE(chain_id,tx_hash,ordinal), UNIQUE(event_id,project_id,trade_id),
 FOREIGN KEY(chain_id,tx_hash,ordinal) REFERENCES huetix_m0.inbox(chain_id,tx_hash,ordinal)
);
CREATE TABLE IF NOT EXISTS huetix_m0.callback_outbox (
 event_id text PRIMARY KEY, project_id text NOT NULL, trade_id text NOT NULL UNIQUE,
 destination text NOT NULL, key_ref text NOT NULL, key_version text NOT NULL, signed_body bytea NOT NULL CHECK (octet_length(signed_body) BETWEEN 1 AND 4096),
 UNIQUE(event_id,project_id,trade_id),
 FOREIGN KEY(event_id,project_id,trade_id) REFERENCES huetix_m0.payment_effects(event_id,project_id,trade_id)
);
CREATE TABLE IF NOT EXISTS huetix_m0.settlement_results (
 chain_id bigint NOT NULL, tx_hash text NOT NULL, ordinal bigint NOT NULL,
 disposition text NOT NULL, project_id text, trade_id text, paid_event_id text UNIQUE,
 PRIMARY KEY(chain_id,tx_hash,ordinal),
 FOREIGN KEY(chain_id,tx_hash,ordinal) REFERENCES huetix_m0.inbox(chain_id,tx_hash,ordinal),
 FOREIGN KEY(paid_event_id,project_id,trade_id) REFERENCES huetix_m0.callback_outbox(event_id,project_id,trade_id),
 CHECK ((disposition='booked' AND project_id IS NOT NULL AND trade_id IS NOT NULL AND paid_event_id IS NOT NULL) OR
  (disposition IN ('cancelled_order','already_paid','inconsistent_quote') AND project_id IS NOT NULL AND trade_id IS NOT NULL AND paid_event_id IS NULL) OR
  (disposition IN ('unmatched','ambiguous','legacy_boundary') AND project_id IS NULL AND trade_id IS NULL AND paid_event_id IS NULL))
);
CREATE OR REPLACE FUNCTION huetix_m0.protect_settled_row() RETURNS trigger LANGUAGE plpgsql AS $fn$
BEGIN RAISE EXCEPTION 'settled evidence is immutable'; END $fn$;
CREATE OR REPLACE TRIGGER protect_effect BEFORE UPDATE OR DELETE ON huetix_m0.payment_effects FOR EACH ROW EXECUTE FUNCTION huetix_m0.protect_settled_row();
CREATE OR REPLACE TRIGGER protect_outbox BEFORE UPDATE OR DELETE ON huetix_m0.callback_outbox FOR EACH ROW EXECUTE FUNCTION huetix_m0.protect_settled_row();
CREATE OR REPLACE TRIGGER protect_disposition BEFORE UPDATE OR DELETE ON huetix_m0.settlement_results FOR EACH ROW EXECUTE FUNCTION huetix_m0.protect_settled_row();
`

type pgStore struct{ db *sql.DB }
type pgTx struct{ tx *sql.Tx }

func (s pgStore) InTx(ctx context.Context, fn func(Tx) error) error {
	return inBSCSettlementTx(ctx, s.db, func(tx *sql.Tx) error { return fn(pgTx{tx}) })
}

func inBSCSettlementTx(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) error {
	c, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	t, err := c.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer t.Rollback()
	if err = fn(t); err != nil {
		return err
	}
	if err = t.Commit(); err != nil {
		// Never reconcile on the connection whose acknowledgement was lost.
		_ = c.Raw(func(any) error { return driver.ErrBadConn })
		return fmt.Errorf("%w: %w", ErrUnknownCommit, err)
	}
	return nil
}

type queryRower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readOutcome(ctx context.Context, q queryRower, k Key) (r Result, ok bool, err error) {
	var sideOK bool
	r.Key = k
	err = q.QueryRowContext(ctx, `SELECT r.disposition,coalesce(r.project_id,''),coalesce(r.trade_id,''),
 CASE WHEN r.disposition='booked' THEN
   r.paid_event_id=e.event_id AND e.trade_id=r.trade_id AND e.project_id=r.project_id
   AND b.event_id=e.event_id AND b.project_id=e.project_id AND b.trade_id=e.trade_id AND o.status='paid'
 ELSE e.event_id IS NULL END
 FROM huetix_m0.settlement_results r
 LEFT JOIN huetix_m0.payment_effects e ON (e.chain_id,e.tx_hash,e.ordinal)=(r.chain_id,r.tx_hash,r.ordinal)
 LEFT JOIN huetix_m0.callback_outbox b ON b.event_id=e.event_id
 LEFT JOIN huetix_m0.orders o ON o.trade_id=r.trade_id AND o.project_id=r.project_id
 WHERE (r.chain_id,r.tx_hash,r.ordinal)=($1,$2,$3)`, k.ChainID, k.TxHash, k.Ordinal).Scan(&r.Disposition, &r.ProjectID, &r.TradeID, &sideOK)
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, false, nil
	}
	if err != nil {
		return Result{}, false, err
	}
	if !sideOK || !validResult(r, k) {
		return Result{}, false, ErrInvalid
	}
	return r, true, nil
}
func (s pgStore) FreshOutcome(ctx context.Context, k Key) (Result, bool, error) {
	return readOutcome(ctx, s.db, k)
}

func (t pgTx) LockInbox(ctx context.Context, k Key) (e Event, prior *Result, err error) {
	e.Key = k
	var incident bool
	var state string
	err = t.tx.QueryRowContext(ctx, `SELECT contract,recipient,raw_amount::text,block_height,block_time,incident,state
 FROM huetix_m0.inbox WHERE (chain_id,tx_hash,ordinal)=($1,$2,$3) FOR UPDATE`, k.ChainID, k.TxHash, k.Ordinal).Scan(&e.Contract, &e.Recipient, &e.RawAmount, &e.BlockHeight, &e.BlockTime, &incident, &state)
	if err != nil {
		return
	}
	if incident {
		return e, &Result{Key: k, Disposition: Incident}, nil
	}
	old, ok, err := readOutcome(ctx, t.tx, k)
	if err != nil {
		return e, nil, err
	}
	if ok {
		if (old.Disposition == Booked && state != "settled") || (old.Disposition != Booked && state != "review") {
			return e, nil, ErrInvalid
		}
		return e, &old, nil
	}
	if state != "pending" {
		return e, nil, ErrInvalid
	}
	return e, nil, nil
}

const bscLockedOrdersSource = ` FROM huetix_m0.orders o
 LEFT JOIN huetix_m0.callback_versions c ON c.project_id=o.project_id AND c.version=o.callback_version`

const bscLockedOrdersPredicate = `
 WHERE o.project_id=$1 AND o.chain_id=$2 AND o.token_contract=$3 AND o.recipient=$4 AND o.payable_raw=$5::numeric
 AND o.start_height<=$6 AND o.created_at<$7 AND o.expires_at>$8 ORDER BY o.trade_id FOR UPDATE OF o`

const bscLockedOrdersScope = bscLockedOrdersSource + bscLockedOrdersPredicate

type bscLockedProjection func(context.Context, *sql.Tx, string, Event) ([]Order, error)

func (t pgTx) LockOrders(ctx context.Context, e Event) (string, []Order, error) {
	return t.lockOrders(ctx, e, nil)
}

func (t pgTx) lockOrders(ctx context.Context, e Event, project bscLockedProjection) (string, []Order, error) {
	var owner string
	err := t.tx.QueryRowContext(ctx, "SELECT project_id FROM huetix_m0.recipients WHERE address=$1 FOR UPDATE", e.Recipient).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	if project != nil {
		orders, err := project(ctx, t.tx, owner, e)
		return owner, orders, err
	}
	sec := time.Unix(int64(e.BlockTime), 0).UTC()
	// The exact numeric predicate compares against an already validated integer
	// receipt. Strip only the stored zero scale in the SELECT projection; never
	// truncate the comparison or change an order's saved value.
	rows, err := t.tx.QueryContext(ctx, `SELECT o.project_id,o.trade_id,o.external_order_id,o.chain_id,o.token_contract,o.recipient,
 trunc(o.payable_raw)::text,o.price_usd::text,o.payable_usdt::text,o.amount_policy,o.start_height,o.created_at,o.expires_at,
 o.status,coalesce(c.destination,''),o.callback_version::text`+bscLockedOrdersScope, owner, e.Key.ChainID, e.Contract, e.Recipient, e.RawAmount, e.BlockHeight, sec.Add(time.Second), sec)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	var orders []Order
	for rows.Next() {
		var o Order
		var policy, status string
		err = rows.Scan(&o.ProjectID, &o.TradeID, &o.ExternalID, &o.ChainID, &o.Contract, &o.Recipient, &o.RawAmount, &o.PriceUSD, &o.FinalUSDT, &policy, &o.FirstHeight, &o.CreatedAt, &o.ExpiresAt, &status, &o.Callback.Destination, &o.Callback.KeyVersion)
		if err != nil {
			return "", nil, err
		}
		switch policy {
		case CentPolicy:
			o.Policy = Cent
		case LegacyPolicy:
			o.Policy = LegacyWholeSecond
		default:
			return "", nil, ErrInvalid
		}
		switch status {
		case "waiting":
			o.State = Waiting
		case "paid":
			o.State = Paid
		case "expired":
			o.State = Expired
		case "cancelled":
			o.State = Cancelled
		default:
			return "", nil, ErrInvalid
		}
		o.Callback.KeyRef = "project-callback"
		orders = append(orders, o)
	}
	return owner, orders, rows.Err()
}

// LegacyPolicy identifies only rows explicitly imported with the original
// whole-second/microsecond semantics. Unknown legacy policies fail closed.
const LegacyPolicy = "legacy-half-up18"

func (t pgTx) FrozenKey(ctx context.Context, o Order) ([]byte, error) {
	v, err := strconv.ParseInt(o.Callback.KeyVersion, 10, 64)
	if err != nil || v < 1 {
		return nil, ErrInvalid
	}
	var secret []byte
	// The order FK pins its project/version. The normal runtime may insert a new
	// version, but cannot update or delete an existing one; no row lock is needed.
	err = t.tx.QueryRowContext(ctx, "SELECT signing_key FROM huetix_m0.callback_versions WHERE project_id=$1 AND version=$2 AND destination=$3", o.ProjectID, v, o.Callback.Destination).Scan(&secret)
	if err != nil {
		return nil, err
	}
	if len(secret) == 0 {
		return nil, ErrInvalid
	}
	return secret, nil
}
func (t pgTx) StagePaid(ctx context.Context, e Event, o Order, b Outbox) error {
	res, err := t.tx.ExecContext(ctx, `UPDATE huetix_m0.orders SET status='paid' WHERE trade_id=$1 AND project_id=$2 AND status IN ('waiting','expired')
 AND chain_id=$3 AND token_contract=$4 AND recipient=$5 AND payable_raw=$6::numeric`, o.TradeID, o.ProjectID, e.Key.ChainID, e.Contract, e.Recipient, e.RawAmount)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return ErrInvalid
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO huetix_m0.payment_effects(event_id,chain_id,tx_hash,ordinal,project_id,trade_id) VALUES($1,$2,$3,$4,$5,$6)`, b.EventID, e.Key.ChainID, e.Key.TxHash, e.Key.Ordinal, o.ProjectID, o.TradeID)
	if err != nil {
		return err
	}
	message, err := delivery.OverlayLinkV2(ctx, t.tx, delivery.Message{
		ProjectID: b.ProjectID, TradeID: b.TradeID, Destination: b.Snapshot.Destination, KeyRef: b.Snapshot.KeyRef, KeyVersion: b.Snapshot.KeyVersion, Body: b.SignedBody,
	}, delivery.LinkV2Payment{EventID: b.EventID, ExternalID: o.ExternalID, Method: "usdt.bep20", USD: o.PriceUSD, RawAmount: e.RawAmount, TxID: e.Key.TxHash})
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO huetix_m0.callback_outbox(event_id,project_id,trade_id,destination,key_ref,key_version,signed_body) VALUES($1,$2,$3,$4,$5,$6,$7)`, b.EventID, b.ProjectID, b.TradeID, message.Destination, message.KeyRef, message.KeyVersion, message.Body)
	return err
}
func (t pgTx) CompleteInbox(ctx context.Context, r Result) error {
	var pid any
	var state = "review"
	if r.Disposition == Booked {
		v, err := r.Key.ID()
		if err != nil {
			return err
		}
		pid = v
		state = "settled"
	}
	_, err := t.tx.ExecContext(ctx, `INSERT INTO huetix_m0.settlement_results(chain_id,tx_hash,ordinal,disposition,project_id,trade_id,paid_event_id)
 VALUES($1,$2,$3,$4,nullif($5,''),nullif($6,''),$7)`, r.Key.ChainID, r.Key.TxHash, r.Key.Ordinal, r.Disposition, r.ProjectID, r.TradeID, pid)
	if err != nil {
		return err
	}
	res, err := t.tx.ExecContext(ctx, `UPDATE huetix_m0.inbox SET state=$4 WHERE chain_id=$1 AND tx_hash=$2 AND ordinal=$3 AND state='pending' AND NOT incident`, r.Key.ChainID, r.Key.TxHash, r.Key.Ordinal, state)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return ErrInvalid
	}
	return nil
}

type Worker struct {
	db                 *sql.DB
	sign               Materialize
	fixedFiatReadDrain bool
	manualFiatV2Drain  bool
}

func NewWorker(db *sql.DB, sign Materialize) (*Worker, error) {
	if db == nil || sign == nil {
		return nil, ErrInvalid
	}
	return &Worker{db: db, sign: sign}, nil
}

// Process is idempotent; retry the same key after uncertain commit.
func (w *Worker) Process(ctx context.Context, k Key) (Result, error) {
	if w.manualFiatV2Drain {
		return Settle(ctx, manualFiatV2DrainStore{pgStore{w.db}}, k, w.sign)
	}
	if w.fixedFiatReadDrain {
		return Settle(ctx, fixedFiatReadDrainStore{pgStore{w.db}}, k, w.sign)
	}
	return Settle(ctx, pgStore{w.db}, k, w.sign)
}
func (w *Worker) Step(ctx context.Context) (int, error) {
	return stepBSCSettlement(ctx, w.db, w.Process)
}

func stepBSCSettlement(ctx context.Context, db *sql.DB, process func(context.Context, Key) (Result, error)) (int, error) {
	rows, err := db.QueryContext(ctx, `SELECT chain_id,tx_hash,ordinal FROM huetix_m0.inbox WHERE state='pending' AND NOT incident ORDER BY block_height,tx_index,ordinal LIMIT 64`)
	if err != nil {
		return 0, err
	}
	var keys []Key
	for rows.Next() {
		var k Key
		if err = rows.Scan(&k.ChainID, &k.TxHash, &k.Ordinal); err != nil {
			rows.Close()
			return 0, err
		}
		keys = append(keys, k)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	n := 0
	var first error
	for _, k := range keys {
		if _, err = process(ctx, k); err != nil {
			if first == nil {
				first = err
			}
			if ctx.Err() != nil {
				break
			}
		} else {
			n++
		}
	}
	return n, first
}
func (w *Worker) Run(ctx context.Context, onError func(error)) {
	for ctx.Err() == nil {
		n, err := w.Step(ctx)
		if err != nil && ctx.Err() == nil && onError != nil {
			onError(errors.New("settlement queue unavailable"))
		}
		if n > 0 && err == nil {
			continue
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
