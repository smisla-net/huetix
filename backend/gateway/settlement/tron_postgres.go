package settlement

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strconv"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/tronrail"
)

type tronKey struct {
	network, txID, kind string
	index               int
}

func (k tronKey) id() string {
	return k.network + ":" + k.txID + ":" + k.kind + ":" + strconv.Itoa(k.index)
}

type tronCandidate struct {
	tronKey
	project, method, recipient string
}

const nextTRONCandidateSQL = `
SELECT i.network,i.tx_id,i.event_kind,i.event_index,r.project_id,i.method,i.recipient_hex
FROM huetix_m0.tron_inbox i
JOIN huetix_m0.tron_scan_watch w USING(method,recipient_hex)
JOIN huetix_m0.tron_recipients r USING(recipient_hex)
WHERE NOT w.held AND NOT EXISTS (
 SELECT 1 FROM huetix_m0.tron_dispositions d WHERE (d.network,d.tx_id,d.event_kind,d.event_index)=(i.network,i.tx_id,i.event_kind,i.event_index))
ORDER BY i.block_time_ms,i.network,i.tx_id,i.event_kind,i.event_index LIMIT 1`

// SettleTRONNext consumes only the canonical durable source inbox. Settlement
// locks project -> watch -> invoice, the same outer serialization as issuance.
// No receipt or payment amount from the HTTP client can enter this path.
func SettleTRONNext(ctx context.Context, db *sql.DB) (bool, error) {
	if db == nil {
		return false, ErrInvalid
	}
	var c tronCandidate
	err := db.QueryRowContext(ctx, nextTRONCandidateSQL).Scan(&c.network, &c.txID, &c.kind, &c.index, &c.project, &c.method, &c.recipient)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	worked, err := settleTRONCandidate(ctx, db, c)
	if !errors.Is(err, ErrUnknownCommit) {
		return worked, err
	}
	// The suspect connection was discarded before this read. Every successful
	// disposition and its corresponding effects were one transaction.
	var coherent bool
	e := db.QueryRowContext(ctx, `
SELECT CASE WHEN d.disposition='booked' THEN
  COALESCE(e.event_id=d.paid_event_id AND b.event_id=e.event_id AND o.status='paid',false)
 ELSE e.event_id IS NULL END
FROM huetix_m0.tron_dispositions d
LEFT JOIN huetix_m0.payment_effects e ON (e.tron_network,e.tron_tx_id,e.tron_event_kind,e.tron_event_index)=(d.network,d.tx_id,d.event_kind,d.event_index)
LEFT JOIN huetix_m0.callback_outbox b ON b.event_id=e.event_id
LEFT JOIN huetix_m0.orders o ON (o.project_id,o.trade_id)=(d.project_id,d.trade_id)
WHERE (d.network,d.tx_id,d.event_kind,d.event_index)=($1,$2,$3,$4)`, c.network, c.txID, c.kind, c.index).Scan(&coherent)
	if e == nil && coherent {
		return true, nil
	}
	return false, err
}

func settleTRONCandidate(ctx context.Context, db *sql.DB, c tronCandidate) (bool, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var lock string
	if err = tx.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 FOR UPDATE`, c.project).Scan(&lock); err != nil {
		return false, err
	}
	var held bool
	var start int64
	if err = tx.QueryRowContext(ctx, `SELECT held,start_height FROM huetix_m0.tron_scan_watch WHERE method=$1 AND recipient_hex=$2 FOR UPDATE`,
		c.method, c.recipient).Scan(&held, &start); err != nil {
		return false, err
	}
	if held {
		return false, nil
	}
	var raw, base58 string
	var height, ms int64
	err = tx.QueryRowContext(ctx, `
SELECT trunc(i.amount_raw)::text,i.block_number,i.block_time_ms,r.recipient_base58
FROM huetix_m0.tron_inbox i JOIN huetix_m0.tron_recipients r USING(recipient_hex)
WHERE (i.network,i.tx_id,i.event_kind,i.event_index)=($1,$2,$3,$4)
  AND i.method=$5 AND i.recipient_hex=$6 AND r.project_id=$7
  AND NOT EXISTS(SELECT 1 FROM huetix_m0.tron_dispositions d WHERE (d.network,d.tx_id,d.event_kind,d.event_index)=(i.network,i.tx_id,i.event_kind,i.event_index))`,
		c.network, c.txID, c.kind, c.index, c.method, c.recipient, c.project).Scan(&raw, &height, &ms, &base58)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if c.network != tronrail.Network || (c.method == tronrail.USDT && c.kind != "trc20_log") ||
		(c.method == tronrail.TRX && (c.kind != "native_transfer" || c.index != 0)) ||
		(c.method != tronrail.USDT && c.method != tronrail.TRX) || height <= 0 || ms <= 0 {
		return false, ErrInvalid
	}
	var tradeID, paidID any
	reason := "legacy_boundary"
	if height > start {
		var trade, external, status, usd, amount, version string
		at := time.UnixMilli(ms).UTC()
		rows, e := tx.QueryContext(ctx, `
SELECT trade_id,external_order_id,status,price_usd::text,tron_amount::text,callback_version::text
FROM huetix_m0.orders
WHERE tron_typed AND project_id=$1 AND method=$2 AND tron_recipient_hex=$3 AND payable_raw=$4::text::numeric
 AND created_at<=$5 AND $5<expires_at AND tron_start_height<$6
ORDER BY trade_id LIMIT 2 FOR UPDATE`, c.project, c.method, c.recipient, raw, at, height)
		if e != nil {
			return false, e
		}
		count := 0
		for rows.Next() {
			count++
			e = rows.Scan(&trade, &external, &status, &usd, &amount, &version)
			if e != nil {
				rows.Close()
				return false, e
			}
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return false, e
		}
		switch {
		case count == 0:
			reason = "unmatched"
		case count != 1:
			reason = "ambiguous"
		case status == "cancelled":
			reason = "cancelled"
			tradeID = trade
		case status == "paid":
			reason = "already_paid"
			tradeID = trade
		case status == "waiting" || status == "expired":
			if e = bookTRON(ctx, tx, c, trade, external, base58, raw, usd, amount, version); e != nil {
				return false, e
			}
			reason = "booked"
			tradeID = trade
			paidID = c.id()
		default:
			return false, ErrInvalid
		}
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO huetix_m0.tron_dispositions(network,tx_id,event_kind,event_index,disposition,project_id,trade_id,paid_event_id)
VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, c.network, c.txID, c.kind, c.index, reason, c.project, tradeID, paidID)
	if err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return false, ErrUnknownCommit
	}
	return true, nil
}

func bookTRON(ctx context.Context, tx *sql.Tx, c tronCandidate, trade, external, base58, raw, usd, amount, version string) error {
	var dest, key string
	err := tx.QueryRowContext(ctx, `SELECT destination,signing_key FROM huetix_m0.callback_versions
WHERE project_id=$1 AND version=$2::text::bigint AND tron_profile='epusdt-tron-amount-v1'`,
		c.project, version).Scan(&dest, &key)
	if err != nil {
		return err
	}
	const ref = "project-callback"
	contract := ""
	if c.method == tronrail.USDT {
		contract = tronrail.USDTContract
	}
	wire, err := delivery.FreezeTRON(delivery.TRONSnapshot{
		ProjectID: c.project, TradeID: trade, OrderID: external, Destination: dest, KeyRef: ref, KeyVersion: version, USD: usd,
		Method: c.method, Contract: contract, Recipient: base58, Amount: amount, AmountRaw: raw, TxID: c.txID, EventKind: c.kind, EventIndex: c.index},
		delivery.SigningKey{ProjectID: c.project, Ref: ref, Version: version, Secret: []byte(key)})
	if err != nil {
		return err
	}
	wire, err = delivery.OverlayLinkV2(ctx, tx, wire, delivery.LinkV2Payment{
		EventID: c.id(), ExternalID: external, Method: c.method, USD: usd, RawAmount: raw, TxID: c.txID,
	})
	if err != nil {
		return err
	}

	_, err = tx.ExecContext(ctx, `
INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,tron_network,tron_tx_id,tron_event_kind,tron_event_index,tron_method,tron_recipient_hex,tron_raw)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::text::numeric)`, c.id(), c.project, trade, c.network, c.txID, c.kind, c.index, c.method, c.recipient, raw)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO huetix_m0.callback_outbox(event_id,project_id,trade_id,destination,key_ref,key_version,signed_body)
VALUES($1,$2,$3,$4,$5,$6,$7)`, c.id(), c.project, trade, wire.Destination, wire.KeyRef, wire.KeyVersion, wire.Body)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE huetix_m0.orders SET status='paid'
WHERE project_id=$1 AND trade_id=$2 AND method=$3 AND status IN ('waiting','expired')`, c.project, trade, c.method)
	if err != nil {
		return err
	}
	if n, e := res.RowsAffected(); e != nil || n != 1 {
		return ErrInvalid
	}
	return nil
}
