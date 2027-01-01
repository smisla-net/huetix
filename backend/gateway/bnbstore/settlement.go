package bnbstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"strconv"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

const NativeCallbackProfile = "epusdt-bsc-bnb-v1"

var ErrObservationNotFound = errors.New("native BNB observation not found")

type NativeResult struct {
	TxHash, ProjectID, TradeID, EventID string
	Disposition                         settlement.Disposition
}

// Consumer settles immutable observations committed by the native BNB verifier
// and store. It resolves the project from recorded evidence and accepts no
// order reference or merchant-supplied fact. It opens no provider or merchant
// connection.
type Consumer struct{ DB *sql.DB }

type nativeObservation struct {
	txHash, project, recipient, raw string
	height, stamp                   int64
}

type nativePayable struct {
	trade, external, usd, status, destination, secret string
	version                                           int64
}

type nativeQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func nativeEventID(txHash string) string { return "bsc.bnb:56:" + txHash }

func (c Consumer) Process(ctx context.Context, txHash string) (NativeResult, error) {
	if c.DB == nil || !validHex(txHash, 64) {
		return NativeResult{}, ErrInvalid
	}
	conn, err := c.DB.Conn(ctx)
	if err != nil {
		return NativeResult{}, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return NativeResult{}, err
	}
	defer tx.Rollback()
	ob, err := loadNativeObservation(ctx, tx, txHash)
	if err != nil {
		return NativeResult{}, err
	}
	// All BNB issuance and settlement for a project serialize on the same
	// row. Observations are immutable, so resolving the owner above does
	// not widen the locked scope. Read the disposition only under this lock.
	var locked string
	if err = tx.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 FOR UPDATE`, ob.project).Scan(&locked); err != nil {
		return NativeResult{}, err
	}
	if prior, found, err := readNativeOutcome(ctx, tx, ob); err != nil || found {
		return prior, err
	}

	// Read committed state AFTER taking the same scoped row lock that a
	// qualified hold must obtain. Historical replay above is read-only.
	held, err := lockNativeFence(ctx, tx, ob.project, ob.recipient, false)
	if err != nil {
		return NativeResult{}, err
	}
	if held {
		return NativeResult{}, ErrSettlementHeld
	}
	// A checking singleton was committed before any remote result exists.
	// Hold this shared lock through a NEW disposition, but never read a
	// provider here or gate immutable replay above.
	var probing, frozen bool
	if err := tx.QueryRowContext(ctx, `SELECT probe_checking,held_hash IS NOT NULL
	  FROM huetix_m0.bnb_scan_state WHERE singleton FOR SHARE`).Scan(&probing, &frozen); err != nil {
		return NativeResult{}, err
	}
	if frozen {
		return NativeResult{}, ErrSettlementHeld
	}
	if probing {
		return NativeResult{}, ErrFrontierProbePending
	}
	order, result, err := matchNative(ctx, tx, ob)
	if err != nil {
		return NativeResult{}, err
	}
	if result.Disposition == settlement.Booked {
		result.EventID = nativeEventID(txHash)
		if err := bookNative(ctx, tx, ob, order, result.EventID); err != nil {
			return NativeResult{}, err
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.bnb_settlement_results
		(chain_id,method,tx_hash,project_id,recipient,raw_wei,disposition,trade_id,paid_event_id)
		VALUES (56,'bsc.bnb',$1,$2,$3,$4::numeric,$5,nullif($6,''),nullif($7,''))`,
		ob.txHash, ob.project, ob.recipient, ob.raw, result.Disposition, result.TradeID, result.EventID); err != nil {
		return NativeResult{}, err
	}
	if err = tx.Commit(); err != nil {
		// Unknown is not rollback. Discard the potentially ambiguous connection
		// and read the committed observation/effect/outbox before any retry.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
		if prior, found, readErr := readNativeOutcome(ctx, c.DB, ob); readErr == nil && found {
			return prior, nil
		}
		return NativeResult{}, fmt.Errorf("%w: %w", settlement.ErrUnknownCommit, err)
	}
	return result, nil
}

func loadNativeObservation(ctx context.Context, q nativeQueryer, txHash string) (nativeObservation, error) {
	ob := nativeObservation{txHash: txHash}
	err := q.QueryRowContext(ctx, `SELECT e.project_id,e.recipient,trunc(e.raw_wei)::text,e.block_height,e.block_time
		FROM huetix_m0.bnb_observations e JOIN huetix_m0.bnb_watch w USING(project_id,recipient)
		JOIN huetix_m0.bnb_scan_state s ON s.singleton
		WHERE (e.chain_id,e.method,e.tx_hash)=(56,'bsc.bnb',$1)
		AND e.block_height BETWEEN w.start_height AND s.height
		AND e.block_time BETWEEN s.initial_time AND s.block_time
		AND (e.block_height<s.height OR (e.block_hash,e.block_time)=(s.block_hash,s.block_time))`, txHash).
		Scan(&ob.project, &ob.recipient, &ob.raw, &ob.height, &ob.stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return nativeObservation{}, ErrObservationNotFound
	}
	if err != nil {
		return nativeObservation{}, err
	}
	if !validProject(ob.project) || !validRecipient(ob.recipient) || !validWei(ob.raw) ||
		ob.height < 2 || ob.stamp <= 0 || ob.stamp > 253402300799 {
		return nativeObservation{}, ErrInvalid
	}
	return ob, nil
}

func matchNative(ctx context.Context, tx *sql.Tx, ob nativeObservation) (nativePayable, NativeResult, error) {
	result := NativeResult{TxHash: ob.txHash, ProjectID: ob.project, Disposition: settlement.Unmatched}
	// Match all states first. Excluding cancelled/Paid before ambiguity
	// detection could turn a historically ambiguous amount into a credit.
	rows, err := tx.QueryContext(ctx, `SELECT o.trade_id,o.external_order_id,trim_scale(o.price_usd)::text,o.status,
		o.callback_version,c.destination,c.signing_key
		FROM huetix_m0.orders o JOIN huetix_m0.callback_versions c
		ON (c.project_id,c.version)=(o.project_id,o.callback_version)
		JOIN huetix_m0.bnb_gross_pilot g ON
		  (g.project_id,g.recipient,g.callback_version,g.callback_profile)=(o.project_id,o.bnb_recipient,o.callback_version,o.bnb_callback_profile)
		WHERE (o.project_id,o.bnb_recipient,o.payable_raw)=($1,$2,$3::numeric)
		AND o.method='bsc.bnb' AND o.chain_id=56 AND o.token_contract IS NULL
		AND o.bnb_callback_profile=$4 AND o.amount_policy=$5
		AND o.start_height<=$6 AND o.created_at<=$7 AND $7<o.expires_at
		ORDER BY o.trade_id LIMIT 2 FOR UPDATE OF o`,
		ob.project, ob.recipient, ob.raw, NativeCallbackProfile, NativeAmountPolicy, ob.height, time.Unix(ob.stamp, 0).UTC())
	if err != nil {
		return nativePayable{}, NativeResult{}, err
	}
	defer rows.Close()
	var one nativePayable
	var matches int
	for rows.Next() {
		if err := rows.Scan(&one.trade, &one.external, &one.usd, &one.status, &one.version, &one.destination, &one.secret); err != nil {
			return nativePayable{}, NativeResult{}, err
		}
		matches++
	}
	if err := rows.Err(); err != nil {
		return nativePayable{}, NativeResult{}, err
	}
	switch matches {
	case 0:
		return nativePayable{}, result, nil
	case 2:
		result.Disposition = settlement.Ambiguous
		return nativePayable{}, result, nil
	}
	result.TradeID = one.trade
	switch one.status {
	case "paid":
		result.Disposition = settlement.AlreadyPaid
	case "cancelled":
		result.Disposition = settlement.CancelledOrder
	case "waiting", "expired":
		result.Disposition = settlement.Booked
	default:
		return nativePayable{}, NativeResult{}, ErrInvalid
	}
	return one, result, nil
}

func bookNative(ctx context.Context, tx *sql.Tx, ob nativeObservation, o nativePayable, id string) error {
	body, err := freezeNativeCallback(ob, o, id)
	if err != nil {
		return err
	}
	status, err := tx.ExecContext(ctx, `UPDATE huetix_m0.orders SET status='paid'
		WHERE (trade_id,project_id,bnb_recipient,payable_raw)=($1,$2,$3,$4::numeric)
		AND method='bsc.bnb' AND status IN ('waiting','expired')`, o.trade, ob.project, ob.recipient, ob.raw)
	if err != nil {
		return err
	}
	if n, err := status.RowsAffected(); err != nil || n != 1 {
		return ErrInvalid
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,bnb_tx_hash,bnb_recipient,bnb_raw_wei)
		VALUES ($1,$2,$3,$4,$5,$6::numeric)`, id, ob.project, o.trade, ob.txHash, ob.recipient, ob.raw); err != nil {
		return err
	}
	message, err := delivery.OverlayLinkV2(ctx, tx, delivery.Message{
		ProjectID: ob.project, TradeID: o.trade, Destination: o.destination, KeyRef: "project-callback", KeyVersion: strconv.FormatInt(o.version, 10), Body: body,
	}, delivery.LinkV2Payment{EventID: id, ExternalID: o.external, Method: "bsc.bnb", USD: o.usd, RawAmount: ob.raw, TxID: ob.txHash})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.callback_outbox(event_id,project_id,trade_id,destination,key_ref,key_version,signed_body)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		id, ob.project, o.trade, message.Destination, message.KeyRef, message.KeyVersion, message.Body)
	return err
}

func readNativeOutcome(ctx context.Context, q nativeQueryer, ob nativeObservation) (NativeResult, bool, error) {
	r := NativeResult{TxHash: ob.txHash, ProjectID: ob.project}
	var valid bool
	err := q.QueryRowContext(ctx, `SELECT r.disposition,coalesce(r.trade_id,''),coalesce(r.paid_event_id,''),
	  CASE WHEN r.disposition='booked' THEN coalesce(
	    (e.event_id,e.trade_id,e.project_id,e.bnb_recipient,e.bnb_raw_wei)=
	      (r.paid_event_id,r.trade_id,r.project_id,r.recipient,r.raw_wei)
	    AND (b.event_id,b.trade_id,b.project_id)=(r.paid_event_id,r.trade_id,r.project_id)
	    AND o.method='bsc.bnb' AND o.status='paid',false)
	  ELSE e.event_id IS NULL END
	  FROM huetix_m0.bnb_settlement_results r
	  LEFT JOIN huetix_m0.payment_effects e ON e.bnb_tx_hash=r.tx_hash
	  LEFT JOIN huetix_m0.callback_outbox b ON b.event_id=e.event_id
	  LEFT JOIN huetix_m0.orders o ON (o.project_id,o.trade_id)=(r.project_id,r.trade_id)
	  WHERE (r.chain_id,r.method,r.tx_hash,r.project_id,r.recipient,r.raw_wei)
	    =(56,'bsc.bnb',$1,$2,$3,$4::numeric)`,
		ob.txHash, ob.project, ob.recipient, ob.raw).Scan(&r.Disposition, &r.TradeID, &r.EventID, &valid)
	if errors.Is(err, sql.ErrNoRows) {
		return NativeResult{}, false, nil
	}
	if err != nil {
		return NativeResult{}, false, err
	}
	if !valid {
		return NativeResult{}, false, ErrInvalid
	}
	return r, true, nil
}
