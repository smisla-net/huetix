package settlement

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
)

type nativeEthCandidate struct{ txID, project, address string }

func (c nativeEthCandidate) id() string { return ethrail.Network + ":" + c.txID + ":native_transfer" }

// Negative observations are durable in the inbox, but never eligible for
// the settlement queue. No user-supplied txID or history is a credit trigger.
func SettleEthereumNativeNext(ctx context.Context, db *sql.DB) (bool, error) {
	return settleEthereumNativeNext(ctx, db, false)
}

// SettleEthereumNativeNextWithDelegatedIsolation is for schema 17 writers.
// Tagged delegated invoices must never join the ordinary settlement matcher.
func SettleEthereumNativeNextWithDelegatedIsolation(ctx context.Context, db *sql.DB) (bool, error) {
	return settleEthereumNativeNext(ctx, db, true)
}

func settleEthereumNativeNext(ctx context.Context, db *sql.DB, delegatedSchema bool) (bool, error) {
	if db == nil {
		return false, ErrInvalid
	}
	var c nativeEthCandidate
	e := db.QueryRowContext(ctx, `SELECT i.tx_id,r.project_id,i.recipient_hex FROM huetix_m0.eth_native_inbox i
 JOIN huetix_m0.eth_recipients r USING(recipient_hex) JOIN huetix_m0.eth_scan_watch w USING(method,recipient_hex)
 WHERE i.verified AND NOT w.held AND NOT EXISTS(SELECT 1 FROM huetix_m0.eth_native_dispositions d WHERE d.tx_id=i.tx_id)
 ORDER BY i.block_number,i.tx_index LIMIT 1`).Scan(&c.txID, &c.project, &c.address)
	if errors.Is(e, sql.ErrNoRows) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	worked, e := settleEthereumNative(ctx, db, c, delegatedSchema)
	if !errors.Is(e, ErrUnknownCommit) {
		return worked, e
	}
	// A lost COMMIT response is resolved only on a clean connection using
	// the exact canonical event and all linked committed invariants.
	var correct bool
	read := db.QueryRowContext(ctx, `SELECT CASE WHEN d.disposition='booked' THEN coalesce(o.status='paid' AND f.event_id=d.paid_event_id AND b.event_id=f.event_id,false)
 ELSE f.event_id IS NULL END
 FROM huetix_m0.eth_native_dispositions d LEFT JOIN huetix_m0.payment_effects f ON f.eth_native_tx_id=d.tx_id
 LEFT JOIN huetix_m0.orders o ON (o.trade_id,o.project_id)=(d.trade_id,d.project_id)
 LEFT JOIN huetix_m0.callback_outbox b ON (b.event_id,b.trade_id,b.project_id)=(d.paid_event_id,d.trade_id,d.project_id)
 WHERE d.tx_id=$1`, c.txID).Scan(&correct)
	if read == nil && correct {
		return true, nil
	}
	return false, e
}

func settleEthereumNative(ctx context.Context, db *sql.DB, c nativeEthCandidate, delegatedSchema bool) (bool, error) {
	conn, e := db.Conn(ctx)
	if e != nil {
		return false, e
	}
	defer conn.Close()
	tx, e := conn.BeginTx(ctx, nil)
	if e != nil {
		return false, e
	}
	defer tx.Rollback()
	var lock, raw, address string
	var start, height, stamp int64
	var held bool
	if e = tx.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 FOR UPDATE`, c.project).Scan(&lock); e != nil {
		return false, e
	}
	if e = tx.QueryRowContext(ctx, `SELECT held,start_height FROM huetix_m0.eth_scan_watch WHERE (method,recipient_hex)=($1,$2) FOR UPDATE`, ethrail.Native, c.address).Scan(&held, &start); e != nil {
		return false, e
	}
	if held {
		return false, nil
	}
	e = tx.QueryRowContext(ctx, `SELECT trunc(i.amount_raw)::text,i.block_number,i.block_time,r.recipient_display
 FROM huetix_m0.eth_native_inbox i JOIN huetix_m0.eth_recipients r USING(recipient_hex)
 WHERE i.tx_id=$1 AND i.verified AND i.recipient_hex=$2 AND r.project_id=$3
 AND NOT EXISTS(SELECT 1 FROM huetix_m0.eth_native_dispositions d WHERE d.tx_id=i.tx_id)`, c.txID, c.address, c.project).Scan(&raw, &height, &stamp, &address)
	if errors.Is(e, sql.ErrNoRows) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	var tradeID, paidID any
	outcome := "legacy_boundary"
	if height > start {
		const nativeMatch = `SELECT trade_id,external_order_id,status,price_usd::text,eth_amount::text,callback_version::text
   FROM huetix_m0.orders WHERE project_id=$1 AND method=$2 AND eth_recipient_hex=$3 AND payable_raw=$4::text::numeric
   AND created_at<=$5 AND $5<expires_at AND eth_start_height<$6`
		q := nativeMatch
		if delegatedSchema {
			q += " AND eth_delegated_enrollment_id IS NULL"
		}
		rows, e := tx.QueryContext(ctx, q+" ORDER BY trade_id LIMIT 2 FOR UPDATE",
			c.project, ethrail.Native, c.address, raw, time.Unix(stamp, 0).UTC(), height)
		if e != nil {
			return false, e
		}
		var trade, external, status, usd, amount, version string
		count := 0
		for rows.Next() {
			count++
			if e = rows.Scan(&trade, &external, &status, &usd, &amount, &version); e != nil {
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
			outcome = "unmatched"
		case count > 1:
			outcome = "ambiguous"
		case status == "cancelled":
			outcome = "cancelled"
			tradeID = trade
		case status == "paid":
			outcome = "already_paid"
			tradeID = trade
		case status == "waiting" || status == "expired":
			if e = bookNativeEth(ctx, tx, c, trade, external, address, raw, usd, amount, version); e != nil {
				return false, e
			}
			outcome = "booked"
			tradeID = trade
			paidID = c.id()
		default:
			return false, ErrInvalid
		}
	}
	_, e = tx.ExecContext(ctx, `INSERT INTO huetix_m0.eth_native_dispositions(tx_id,disposition,project_id,trade_id,paid_event_id) VALUES($1,$2,$3,$4,$5)`, c.txID, outcome, c.project, tradeID, paidID)
	if e != nil {
		return false, e
	}
	if e = tx.Commit(); e != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return false, ErrUnknownCommit
	}
	return true, nil
}

func bookNativeEth(ctx context.Context, tx *sql.Tx, c nativeEthCandidate, trade, external, address, raw, usd, amount, version string) error {
	msg, e := freezeNativeEthCallback(ctx, tx, c, trade, external, address, raw, usd, amount, version)
	if e != nil {
		return e
	}
	_, e = tx.ExecContext(ctx, `INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,eth_native_tx_id,eth_native_recipient,eth_native_raw)
 VALUES($1,$2,$3,$4,$5,$6::text::numeric)`, c.id(), c.project, trade, c.txID, c.address, raw)
	if e != nil {
		return e
	}
	return storeNativeEthCallbackAndPaid(ctx, tx, c.id(), c.project, trade, msg)
}

func freezeNativeEthCallback(ctx context.Context, tx *sql.Tx, c nativeEthCandidate, trade, external, address, raw, usd, amount, version string) (delivery.Message, error) {
	var dest, key string
	const ref = "project-callback"
	e := tx.QueryRowContext(ctx, `SELECT destination,signing_key FROM huetix_m0.callback_versions WHERE project_id=$1 AND version=$2::text::bigint AND eth_profile='epusdt-ethereum-v1'`, c.project, version).Scan(&dest, &key)
	if e != nil {
		return delivery.Message{}, e
	}
	msg, e := delivery.FreezeEthereum(delivery.EthereumSnapshot{ProjectID: c.project, TradeID: trade, OrderID: external, Destination: dest, KeyRef: ref, KeyVersion: version, USD: usd, Method: ethrail.Native, Recipient: address, Amount: amount, AmountRaw: raw, TxID: c.txID, EventKind: "native_transfer", EventIndex: -1}, delivery.SigningKey{ProjectID: c.project, Ref: ref, Version: version, Secret: []byte(key)})
	if e != nil {
		return delivery.Message{}, e
	}
	return delivery.OverlayLinkV2(ctx, tx, msg, delivery.LinkV2Payment{
		EventID: c.id(), ExternalID: external, Method: ethrail.Native, USD: usd, RawAmount: raw, TxID: c.txID,
	})
}

func storeNativeEthCallbackAndPaid(ctx context.Context, tx *sql.Tx, eventID, project, trade string, msg delivery.Message) error {
	_, e := tx.ExecContext(ctx, `INSERT INTO huetix_m0.callback_outbox(event_id,project_id,trade_id,destination,key_ref,key_version,signed_body)
 VALUES($1,$2,$3,$4,$5,$6,$7)`, eventID, project, trade, msg.Destination, msg.KeyRef, msg.KeyVersion, msg.Body)
	if e != nil {
		return e
	}
	n, e := tx.ExecContext(ctx, `UPDATE huetix_m0.orders SET status='paid' WHERE project_id=$1 AND trade_id=$2 AND method=$3 AND status IN ('waiting','expired')`, project, trade, ethrail.Native)
	if e != nil {
		return e
	}
	count, e := n.RowsAffected()
	if e != nil || count != 1 {
		return ErrInvalid
	}
	return nil
}
