package settlement

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
)

type delegatedSettlementCandidate struct {
	nativeEthCandidate
	trade, enrollment string
}

// SettleEthereumDelegatedNext consumes a positive durable delegated proof;
// it never calls a provider. Only the exact immutable order snapshot can be
// booked, and the existing signed callback and global native event ID are used.
func SettleEthereumDelegatedNext(ctx context.Context, db *sql.DB) (bool, error) {
	if db == nil {
		return false, ErrInvalid
	}
	var c delegatedSettlementCandidate
	err := db.QueryRowContext(ctx, `SELECT p.tx_id,p.project_id,p.recipient_hex,p.trade_id,f.enrollment_id
 FROM huetix_m0.eth_delegated_positive p
 JOIN huetix_m0.eth_delegated_job j ON j.tx_id=p.tx_id AND j.state='positive'
 JOIN huetix_m0.eth_delegated_fact f ON f.tx_id=p.tx_id
 JOIN huetix_m0.eth_delegated_watch w ON w.enrollment_id=f.enrollment_id
 WHERE NOT w.held AND NOT EXISTS(SELECT 1 FROM huetix_m0.eth_delegated_disposition d WHERE d.tx_id=p.tx_id)
 ORDER BY f.block_number,f.tx_index,p.tx_id LIMIT 1`).Scan(&c.txID, &c.project, &c.address, &c.trade, &c.enrollment)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	worked, err := settleEthereumDelegated(ctx, db, c)
	if !errors.Is(err, ErrUnknownCommit) {
		return worked, err
	}
	var consistent bool
	read := db.QueryRowContext(ctx, `SELECT CASE WHEN d.disposition='booked' THEN
  coalesce(o.status='paid' AND e.event_id=d.paid_event_id AND b.event_id=e.event_id,false)
 ELSE e.event_id IS NULL END
 FROM huetix_m0.eth_delegated_disposition d
 JOIN huetix_m0.orders o ON (o.trade_id,o.project_id)=(d.trade_id,d.project_id)
 LEFT JOIN huetix_m0.payment_effects e ON (e.eth_delegated_tx_id,e.trade_id,e.project_id)=(d.tx_id,d.trade_id,d.project_id)
 LEFT JOIN huetix_m0.callback_outbox b ON (b.event_id,b.trade_id,b.project_id)=(d.paid_event_id,d.trade_id,d.project_id)
 WHERE (d.tx_id,d.trade_id,d.project_id)=($1,$2,$3)`, c.txID, c.trade, c.project).Scan(&consistent)
	if read == nil && consistent {
		return true, nil
	}
	return false, err
}

func settleEthereumDelegated(ctx context.Context, db *sql.DB, c delegatedSettlementCandidate) (bool, error) {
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
	var hold bool
	if err = tx.QueryRowContext(ctx, `SELECT held FROM huetix_m0.eth_delegated_watch WHERE enrollment_id=$1 FOR UPDATE`, c.enrollment).Scan(&hold); err != nil {
		return false, err
	}
	if hold {
		return false, nil
	}
	var external, status, raw, addr, usd, amount, keyVersion string
	err = tx.QueryRowContext(ctx, `SELECT o.external_order_id,o.status,trunc(p.raw)::text,o.eth_recipient_display,o.price_usd::text,o.eth_amount::text,o.callback_version::text
 FROM huetix_m0.eth_delegated_positive p JOIN huetix_m0.eth_delegated_job j ON (j.tx_id,j.state)=(p.tx_id,'positive')
 JOIN huetix_m0.eth_delegated_fact f ON f.tx_id=p.tx_id
 JOIN huetix_m0.orders o ON (o.trade_id,o.project_id,o.eth_delegated_enrollment_id)=(p.trade_id,p.project_id,f.enrollment_id)
 WHERE (p.tx_id,p.trade_id,p.project_id,p.recipient_hex,f.enrollment_id)=($1,$2,$3,$4,$5)
 AND o.method='ethereum.eth' AND o.payable_raw=p.raw
 AND o.eth_start_height<f.block_number AND extract(epoch FROM o.created_at)<=f.block_time
 AND f.block_time<extract(epoch FROM o.expires_at)
 AND NOT EXISTS(SELECT 1 FROM huetix_m0.eth_delegated_disposition d WHERE d.tx_id=p.tx_id)
 FOR UPDATE OF o`, c.txID, c.trade, c.project, c.address, c.enrollment).Scan(&external, &status, &raw, &addr, &usd, &amount, &keyVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var paid any
	var outcome string
	switch status {
	case "paid":
		outcome = "already_paid"
	case "cancelled":
		outcome = "cancelled"
	case "waiting", "expired":
		var transferred bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM huetix_m0.payment_effects WHERE event_id=$1)`, c.id()).Scan(&transferred); err != nil {
			return false, err
		}
		if transferred {
			outcome = "already_paid"
			break
		}
		msg, e := freezeNativeEthCallback(ctx, tx, c.nativeEthCandidate, c.trade, external, addr, raw, usd, amount, keyVersion)
		if e != nil {
			return false, e
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,eth_delegated_tx_id)
 VALUES($1,$2,$3,$4)`, c.id(), c.project, c.trade, c.txID); err != nil {
			return false, err
		}
		if err = storeNativeEthCallbackAndPaid(ctx, tx, c.id(), c.project, c.trade, msg); err != nil {
			return false, err
		}
		outcome, paid = "booked", c.id()
	default:
		return false, ErrInvalid
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.eth_delegated_disposition(tx_id,project_id,trade_id,disposition,paid_event_id)
 VALUES($1,$2,$3,$4,$5)`, c.txID, c.project, c.trade, outcome, paid); err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		return false, ErrUnknownCommit
	}
	return true, nil
}
