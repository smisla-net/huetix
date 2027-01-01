package usdcstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

const canonicalUSDCState = "usdc_recorded"

// Consumer processes immutable BSC USDC inbox records. A single transaction
// claims the global BSC key, finalizes the disposition and, for a matched
// payment, records the paid order, effect and outbox entry.
type Consumer struct {
	DB    *sql.DB
	Fence *SettlementFence
}

type receiving struct {
	project, recipient, id, raw string
	height, stamp               uint64
	incident                    bool
}

type payable struct {
	project, trade, external, usd, amount, raw, status, destination, key string
	version                                                              int64
}

func (c Consumer) Process(ctx context.Context, k settlement.Key) (settlement.Result, error) {
	id, err := k.ID()
	if err != nil || c.DB == nil {
		return settlement.Result{}, settlement.ErrInvalid
	}
	cxn, err := c.DB.Conn(ctx)
	if err != nil {
		return settlement.Result{}, err
	}
	defer cxn.Close()
	tx, err := cxn.BeginTx(ctx, nil)
	if err != nil {
		return settlement.Result{}, err
	}
	defer tx.Rollback()

	var owner, recipient string
	err = tx.QueryRowContext(ctx, `SELECT project_id,recipient FROM huetix_m0.usdc_inbox
	  WHERE (chain_id,tx_hash,ordinal)=($1,$2,$3)`, k.ChainID, k.TxHash, k.Ordinal).Scan(&owner, &recipient)
	if err != nil {
		return settlement.Result{}, err
	}
	var locked string
	if err = tx.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 FOR UPDATE`, owner).Scan(&locked); err != nil {
		return settlement.Result{}, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT address FROM huetix_m0.recipients
	  WHERE (project_id,address)=($1,$2) FOR UPDATE`, owner, recipient).Scan(&locked); err != nil {
		return settlement.Result{}, err
	}
	var disputed bool
	var anchor scanner.Header
	if err = tx.QueryRowContext(ctx, `SELECT incident,height,block_hash,block_time FROM huetix_m0.usdc_scan_cursors
	  WHERE (project_id,recipient)=($1,$2) FOR SHARE`, owner, recipient).Scan(&disputed, &anchor.Height, &anchor.Hash, &anchor.Time); err != nil {
		return settlement.Result{}, err
	}
	if !disputed && !c.Fence.Allowed(k, recipient, anchor) {
		return settlement.Result{}, ErrSettlementUnverified
	}
	var e receiving
	err = tx.QueryRowContext(ctx, `SELECT project_id,recipient,event_id,trunc(raw_amount)::text,block_height,block_time,incident
	  FROM huetix_m0.usdc_inbox WHERE (chain_id,tx_hash,ordinal)=($1,$2,$3) AND contract=$4 FOR UPDATE`,
		k.ChainID, k.TxHash, k.Ordinal, Contract).Scan(&e.project, &e.recipient, &e.id, &e.raw, &e.height, &e.stamp, &e.incident)
	if err != nil {
		return settlement.Result{}, err
	}
	if e.project != owner || e.recipient != recipient || e.id != id || e.height == 0 || e.stamp == 0 || e.stamp >= 253402300799 {
		return settlement.Result{}, settlement.ErrInvalid
	}
	if disputed || e.incident {
		return settlement.Result{Key: k, Disposition: settlement.Incident}, nil
	}

	n, err := promote(ctx, tx, k)
	if err != nil {
		return settlement.Result{}, err
	}
	if n == 0 {
		var rail, state string
		var contested bool
		err = tx.QueryRowContext(ctx, `SELECT contract,state,incident FROM huetix_m0.inbox
		    WHERE (chain_id,tx_hash,ordinal)=($1,$2,$3)`, k.ChainID, k.TxHash, k.Ordinal).Scan(&rail, &state, &contested)
		if err != nil {
			return settlement.Result{}, err
		}
		if rail != Contract {
			// The other rail owns this BSC key already. Record only the USDC
			// hold. Never update the other rail's event or advance a cursor.
			if err = holdConflict(ctx, tx, scanner.Event{ChainID: k.ChainID, TxHash: k.TxHash, Ordinal: k.Ordinal, Recipient: recipient}, recipient); err != nil {
				return settlement.Result{}, err
			}
			if err = tx.Commit(); err != nil {
				_ = cxn.Raw(func(any) error { return driver.ErrBadConn })
				return settlement.Result{}, fmt.Errorf("%w: %w", settlement.ErrUnknownCommit, err)
			}
			return settlement.Result{Key: k, Disposition: settlement.Incident}, nil
		}
		if contested {
			return settlement.Result{Key: k, Disposition: settlement.Incident}, nil
		}
		if state != canonicalUSDCState {
			return settlement.Result{}, settlement.ErrInvalid
		}
		prior, ok, err := readUSDCOutcome(ctx, tx, k, e)
		if err != nil {
			return settlement.Result{}, err
		}
		if !ok {
			return settlement.Result{}, settlement.ErrInvalid
		}
		return prior, nil
	}
	match, r, err := findUSDCOrder(ctx, tx, k, e)
	if err != nil {
		return settlement.Result{}, err
	}
	var paidID any
	if r.Disposition == settlement.Booked {
		body, err := freezeUSDC(match, e.recipient, k)
		if err != nil {
			return settlement.Result{}, err
		}
		res, err := tx.ExecContext(ctx, `UPDATE huetix_m0.orders SET status='paid'
		  WHERE (trade_id,project_id,method,token_contract,recipient,payable_raw)=($1,$2,$3,$4,$5,$6::numeric)
		  AND status IN ('waiting','expired')`, match.trade, e.project, Method, Contract, e.recipient, e.raw)
		if err != nil {
			return settlement.Result{}, err
		}
		if rows, err := res.RowsAffected(); err != nil || rows != 1 {
			return settlement.Result{}, settlement.ErrInvalid
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.payment_effects(event_id,chain_id,tx_hash,ordinal,project_id,trade_id)
		  VALUES($1,$2,$3,$4,$5,$6)`, id, k.ChainID, k.TxHash, k.Ordinal, e.project, match.trade); err != nil {
			return settlement.Result{}, err
		}
		message, err := delivery.OverlayLinkV2(ctx, tx, delivery.Message{
			ProjectID: e.project, TradeID: match.trade, Destination: match.destination, KeyRef: "project-callback", KeyVersion: strconv.FormatInt(match.version, 10), Body: body,
		}, delivery.LinkV2Payment{EventID: id, ExternalID: match.external, Method: Method, USD: match.usd, RawAmount: e.raw, TxID: k.TxHash})
		if err != nil {
			return settlement.Result{}, err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.callback_outbox(event_id,project_id,trade_id,destination,key_ref,key_version,signed_body)
		  VALUES($1,$2,$3,$4,$5,$6,$7)`, id, e.project, match.trade, message.Destination, message.KeyRef, message.KeyVersion, message.Body); err != nil {
			return settlement.Result{}, err
		}
		paidID = id
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.settlement_results
	  (chain_id,tx_hash,ordinal,disposition,project_id,trade_id,paid_event_id)
	  VALUES($1,$2,$3,$4,nullif($5,''),nullif($6,''),$7)`,
		k.ChainID, k.TxHash, k.Ordinal, r.Disposition, r.ProjectID, r.TradeID, paidID); err != nil {
		return settlement.Result{}, err
	}
	release, ok := c.Fence.acquire(k, recipient, anchor)
	if !ok {
		return settlement.Result{}, ErrSettlementUnverified
	}
	err = tx.Commit()
	release()
	if err != nil {
		_ = cxn.Raw(func(any) error { return driver.ErrBadConn })
		// Discard the connection whose acknowledgement was lost. Never
		// repeat financial changes before reading the stable committed key.
		_ = cxn.Close()
		if saved, ok, _ := readUSDCOutcome(ctx, c.DB, k, e); ok {
			return saved, nil
		}
		return settlement.Result{}, fmt.Errorf("%w: %w", settlement.ErrUnknownCommit, err)
	}
	return r, nil
}

func promote(ctx context.Context, tx *sql.Tx, k settlement.Key) (int64, error) {
	result, err := tx.ExecContext(ctx, `INSERT INTO huetix_m0.inbox
	  (chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,block_hash,block_height,block_time,tx_index,global_index,state)
	  SELECT chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,block_hash,block_height,block_time,tx_index,global_index,$4
	  FROM huetix_m0.usdc_inbox WHERE (chain_id,tx_hash,ordinal)=($1,$2,$3) AND contract=$5 AND NOT incident
	  ON CONFLICT(chain_id,tx_hash,ordinal) DO NOTHING`, k.ChainID, k.TxHash, k.Ordinal, canonicalUSDCState, Contract)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func findUSDCOrder(ctx context.Context, tx *sql.Tx, k settlement.Key, e receiving) (payable, settlement.Result, error) {
	r := settlement.Result{Key: k, Disposition: settlement.Unmatched}
	var one payable
	sec := time.Unix(int64(e.stamp), 0).UTC()
	rows, err := tx.QueryContext(ctx, `SELECT o.trade_id,o.external_order_id,o.price_usd::text,o.usdc_payable_amount::text,
	  trunc(o.payable_raw)::text,o.status,o.callback_version,c.destination,c.signing_key
	  FROM huetix_m0.orders o JOIN huetix_m0.callback_versions c
	    ON (c.project_id,c.version,c.bsc_usdc_profile)=(o.project_id,o.callback_version,o.usdc_callback_profile)
	  WHERE (o.project_id,o.method,o.chain_id,o.token_contract,o.recipient,o.payable_raw)=($1,$2,56,$3,$4,$5::numeric)
	  AND o.start_height<=$6 AND o.created_at<=$7 AND o.expires_at>$7 AND o.usdc_callback_profile=$8
	  ORDER BY o.trade_id LIMIT 2 FOR UPDATE OF o`,
		e.project, Method, Contract, e.recipient, e.raw, e.height, sec, CallbackProfile)
	if err != nil {
		return payable{}, r, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var o payable
		o.project = e.project
		err = rows.Scan(&o.trade, &o.external, &o.usd, &o.amount, &o.raw, &o.status, &o.version, &o.destination, &o.key)
		if err != nil {
			return payable{}, r, err
		}
		count++
		one = o
	}
	if err = rows.Err(); err != nil {
		return payable{}, r, err
	}
	if count < 1 {
		return payable{}, r, nil
	}
	if count != 1 {
		r.Disposition = settlement.Ambiguous
		return payable{}, r, nil
	}
	r.ProjectID, r.TradeID = e.project, one.trade
	switch one.status {
	case "paid":
		r.Disposition = settlement.AlreadyPaid
	case "cancelled":
		r.Disposition = settlement.CancelledOrder
	case "waiting", "expired":
		r.Disposition = settlement.Booked
	default:
		return payable{}, r, settlement.ErrInvalid
	}
	return one, r, nil
}

func readUSDCOutcome(ctx context.Context, q queryer, k settlement.Key, ob receiving) (settlement.Result, bool, error) {
	r := settlement.Result{Key: k}
	var valid bool
	err := q.QueryRowContext(ctx, `SELECT r.disposition,coalesce(r.project_id,''),coalesce(r.trade_id,''),
	 CASE WHEN r.disposition='booked' THEN coalesce(
	  e.event_id=$6 AND e.event_id=r.paid_event_id AND e.project_id=r.project_id AND e.trade_id=r.trade_id
	  AND b.event_id=e.event_id AND b.project_id=e.project_id AND b.trade_id=e.trade_id
	  AND o.status='paid' AND o.method=$7 AND o.project_id=$8,false)
	 ELSE e.event_id IS NULL END
	 FROM huetix_m0.settlement_results r
	 JOIN huetix_m0.inbox i USING(chain_id,tx_hash,ordinal)
	 JOIN huetix_m0.usdc_inbox u USING(chain_id,tx_hash,ordinal)
	 LEFT JOIN huetix_m0.payment_effects e USING(chain_id,tx_hash,ordinal)
	 LEFT JOIN huetix_m0.callback_outbox b ON b.event_id=e.event_id
	 LEFT JOIN huetix_m0.orders o ON o.trade_id=r.trade_id AND o.project_id=r.project_id
	 WHERE (r.chain_id,r.tx_hash,r.ordinal)=($1,$2,$3) AND i.contract=$4 AND i.state=$5
	 AND (u.event_id,u.project_id,u.recipient)=($6,$8,$9) AND NOT i.incident AND NOT u.incident
	 AND (i.contract,i.topics,i.data,i.sender,i.recipient,i.raw_amount,i.block_hash,i.block_height,i.block_time,i.tx_index,i.global_index)
	    =(u.contract,u.topics,u.data,u.sender,u.recipient,u.raw_amount,u.block_hash,u.block_height,u.block_time,u.tx_index,u.global_index)`,
		k.ChainID, k.TxHash, k.Ordinal, Contract, canonicalUSDCState, ob.id, Method, ob.project, ob.recipient).
		Scan(&r.Disposition, &r.ProjectID, &r.TradeID, &valid)
	if errors.Is(err, sql.ErrNoRows) {
		return settlement.Result{}, false, nil
	}
	if err != nil {
		return settlement.Result{}, false, err
	}
	if !valid || (r.ProjectID != "" && r.ProjectID != ob.project) {
		return settlement.Result{}, false, settlement.ErrInvalid
	}
	return r, true, nil
}
