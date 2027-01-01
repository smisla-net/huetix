package settlement

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"math/big"
	"strconv"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/tonsource"
)

const tonNetwork = "ton-mainnet"

// SettleTONNext consumes only a source-worker event at/below the completed
// durable watch frontier, never caller-supplied receipt evidence. The
// existing BSC sender and delivery queue remain shared.
func SettleTONNext(ctx context.Context, db *sql.DB) (bool, error) {
	return settleTONNext(ctx, db, nil)
}

// TONReceiptCommit is only an opaque wake-up key for the optional receipt
// joiner. It does not confer source, project, generation or append authority.
type TONReceiptCommit struct {
	receiver string
	cursor   tonsource.Cursor
}

func (s TONReceiptCommit) ForReceiver(receiver string) bool {
	return s.receiver != "" && s.receiver == receiver && s.cursor.LT != 0 && s.cursor.Hash != [32]byte{}
}

func (s TONReceiptCommit) Matches(network, receiver string, cursor tonsource.Cursor) bool {
	return network == tonNetwork && s.ForReceiver(receiver) && s.cursor == cursor
}

// SettleTONNextWithReceiptCommit uses the same stock transaction. A nonempty
// signal is returned only after the exact unlinked native disposition COMMIT
// was acknowledged; neither a failed nor an unknown result emits a wake-up.
func SettleTONNextWithReceiptCommit(ctx context.Context, db *sql.DB) (bool, error, TONReceiptCommit) {
	var committed TONReceiptCommit
	worked, err := settleTONNext(ctx, db, &committed)
	return worked, err, committed
}

func settleTONNext(ctx context.Context, db *sql.DB, receipt *TONReceiptCommit) (worked bool, err error) {
	if db == nil {
		return false, errors.New("TON settlement database unavailable")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var account string
	err = tx.QueryRowContext(ctx, `SELECT w.account_raw FROM huetix_m0.ton_watch w
 WHERE w.network='ton-mainnet' AND NOT w.incident AND EXISTS(
  SELECT 1 FROM huetix_m0.ton_inbox i WHERE (i.network,i.account_raw)=(w.network,w.account_raw)
  AND i.lt<=w.last_lt AND NOT i.incident AND NOT EXISTS(
    SELECT 1 FROM huetix_m0.ton_dispositions d WHERE (d.network,d.account_raw,d.tx_hash)=(i.network,i.account_raw,i.tx_hash)))
 ORDER BY w.account_raw LIMIT 1 FOR UPDATE OF w SKIP LOCKED`).Scan(&account)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	var hash, memo []byte
	var value, lt, mode, review, method, jettonOwner, jettonMaster string
	var codeHash []byte
	var proofMC sql.NullInt64
	var received time.Time
	err = tx.QueryRowContext(ctx, `SELECT i.tx_hash,i.memo,COALESCE(trunc(i.raw_amount)::text,''),
       trunc(i.lt)::text,i.mode,i.review,i.tx_at,i.method,coalesce(i.jetton_owner_raw,''),coalesce(i.jetton_master_raw,''),i.jetton_code_hash,i.jetton_verified_mc
 FROM huetix_m0.ton_inbox i JOIN huetix_m0.ton_watch w USING(network,account_raw)
 WHERE i.network='ton-mainnet' AND i.account_raw=$1 AND i.lt<=w.last_lt AND NOT i.incident AND NOT w.incident
   AND NOT EXISTS(SELECT 1 FROM huetix_m0.ton_dispositions d WHERE (d.network,d.account_raw,d.tx_hash)=(i.network,i.account_raw,i.tx_hash))
 ORDER BY i.lt LIMIT 1 FOR UPDATE OF i SKIP LOCKED`, account).Scan(&hash, &memo, &value, &lt, &mode, &review, &received, &method, &jettonOwner, &jettonMaster, &codeHash, &proofMC)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	var project, trade, disposition, paidEvent string
	defer func() {
		if err != nil {
			return
		}
		var id, owner, book any
		if project != "" {
			owner = project
		}
		if trade != "" {
			id = trade
		}
		if paidEvent != "" {
			book = paidEvent
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.ton_dispositions(network,account_raw,tx_hash,disposition,project_id,trade_id,paid_event_id)
    VALUES('ton-mainnet',$1,$2,$3,$4,$5,$6)`, account, hash, disposition, owner, id, book)
		if err == nil {
			err = tx.Commit()
		}
		worked = err == nil
		if receipt != nil && worked && method == "ton.gram" && disposition == "missing_memo" &&
			project == "" && trade == "" && paidEvent == "" && len(hash) == len(receipt.cursor.Hash) {
			// Both values were already read by the stock selector. An
			// unusable optional key cannot change the committed result.
			if logical, parseErr := strconv.ParseUint(lt, 10, 64); parseErr == nil && logical != 0 {
				receipt.receiver = account
				receipt.cursor.LT = logical
				copy(receipt.cursor.Hash[:], hash)
			}
		}
	}()
	if !tonsource.NativeInvoiceMemo(memo) {
		disposition = "missing_memo"
		return false, nil
	}
	qualified := false
	switch method {
	case "ton.gram":
		qualified = mode == tonsource.NativeActive || mode == tonsource.NativeUninit
	case "usdt.ton":
		qualified = mode == "jetton_internal_transfer" && jettonOwner != "" && jettonMaster != "" && len(codeHash) == 32 && proofMC.Valid
	}
	if review != "" || !qualified {
		disposition = "invalid_execution"
		return false, nil
	}
	var orderID, paidRaw, usd, amount, friendly, status, version, anchorLT string
	var created, expires time.Time
	err = tx.QueryRowContext(ctx, `SELECT project_id,trade_id,external_order_id,trunc(payable_raw)::text,price_usd::text,ton_payable_amount::text,
    ton_friendly,status,callback_version::text,trunc(ton_start_lt)::text,created_at,expires_at
 FROM huetix_m0.orders WHERE method=$3 AND ton_receiving_account=$1 AND ton_memo=$2
 AND ($3='ton.gram' OR (ton_owner_raw=$4 AND ton_jetton_master_raw=$5)) FOR UPDATE`, account, string(memo), method, jettonOwner, jettonMaster).
		Scan(&project, &trade, &orderID, &paidRaw, &usd, &amount, &friendly, &status, &version, &anchorLT, &created, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		disposition = "unmatched"
		return false, nil
	}
	if err != nil {
		return false, err
	}
	observed, vOK := new(big.Int).SetString(value, 10)
	expected, qOK := new(big.Int).SetString(paidRaw, 10)
	anchor, aOK := new(big.Int).SetString(anchorLT, 10)
	logical, lOK := new(big.Int).SetString(lt, 10)
	if !vOK || !qOK || !aOK || !lOK || observed.Sign() <= 0 {
		disposition = "invalid_execution"
		return false, nil
	}
	switch {
	case logical.Cmp(anchor) <= 0 || received.Before(created):
		disposition = "legacy_boundary"
		return false, nil
	case !received.Before(expires):
		disposition = "late"
		return false, nil
	case observed.Cmp(expected) < 0:
		disposition = "underpayment"
		return false, nil
	case observed.Cmp(expected) > 0:
		disposition = "overpayment"
		return false, nil
	case status == "cancelled":
		disposition = "cancelled"
		return false, nil
	case status == "paid":
		disposition = "already_paid"
		return false, nil
	case status != "waiting" && status != "expired":
		return false, errors.New("TON saved status invalid")
	}

	var url, key string
	if err = tx.QueryRowContext(ctx, `SELECT destination,signing_key FROM huetix_m0.callback_versions
   WHERE project_id=$1 AND version=$2::text::bigint AND ton_profile='epusdt-ton-memo-v1'`, project, version).Scan(&url, &key); err != nil {
		return false, err
	}
	receiving := hex.EncodeToString(hash)
	const keyRef = "project-callback"
	freeze := delivery.FreezeTON
	if method == "usdt.ton" {
		freeze = delivery.FreezeTONUSDT
	}
	frozen, err := freeze(delivery.TONSnapshot{ProjectID: project, TradeID: trade, OrderID: orderID, Destination: url,
		KeyRef: keyRef, KeyVersion: version, USD: usd, Amount: amount, AmountRaw: paidRaw, Recipient: friendly, Memo: string(memo)}, receiving,
		delivery.SigningKey{ProjectID: project, Ref: keyRef, Version: version, Secret: []byte(key)})
	if err != nil {
		return false, err
	}
	paidEvent = tonNetwork + ":" + account + ":" + receiving
	frozen, err = delivery.OverlayLinkV2(ctx, tx, frozen, delivery.LinkV2Payment{
		EventID: paidEvent, ExternalID: orderID, Method: method, USD: usd, RawAmount: paidRaw, TxID: receiving,
	})
	if err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.payment_effects(event_id,project_id,trade_id,ton_network,ton_account_raw,ton_tx_hash)
 VALUES($1,$2,$3,'ton-mainnet',$4,$5)`, paidEvent, project, trade, account, hash); err != nil {
		return false, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.callback_outbox(event_id,project_id,trade_id,destination,key_ref,key_version,signed_body)
 VALUES($1,$2,$3,$4,$5,$6,$7)`, paidEvent, project, trade, frozen.Destination, frozen.KeyRef, frozen.KeyVersion, frozen.Body); err != nil {
		return false, err
	}
	r, err := tx.ExecContext(ctx, `UPDATE huetix_m0.orders SET status='paid' WHERE trade_id=$1 AND project_id=$2 AND method=$3 AND status IN ('waiting','expired')`, trade, project, method)
	if err != nil {
		return false, err
	}
	if n, e := r.RowsAffected(); e != nil || n != 1 {
		return false, errors.New("TON settlement changed unexpected order")
	}
	disposition = "booked"
	return true, nil
}
