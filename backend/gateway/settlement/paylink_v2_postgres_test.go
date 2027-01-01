package settlement_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/linkv2"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

func TestPayLinkV2BSCSettlementAndDeliveryPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := payLinkSettlementPostgres(t, ctx)
	execute := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	execute(owner.SchemaSQL + orderstore.SchemaSQL + scanner.SchemaSQL + settlement.SchemaSQL + delivery.SchemaSQL)
	execute(`CREATE SCHEMA huetix_coss;
 ALTER TABLE huetix_m0.orders ADD COLUMN method text NOT NULL DEFAULT 'usdt.bep20';` +
		owner.PayLinksSchema + strings.ReplaceAll(linkv2.Schema, "TO huetix_runtime", "TO CURRENT_USER"))
	const project = "prj_11111111111111111111111111111111"
	const buyer = "https://checkout.example.org"
	const originalDestination = "https://legacy.example.org/callback"
	const customDestination = "https://paid.example.org/order"
	const customKey = "private-synthetic-custom-key-example-1234"
	const requestID = "22222222222222222222222222222222"
	const ref = "JPY-1042"
	const method = "usdt.bep20"
	const fiatPrice = "12.30"
	recipient := "0x" + strings.Repeat("3", 40)
	txHash := "0x" + strings.Repeat("4", 64)
	blockHash := "0x" + strings.Repeat("5", 64)
	linkID := strings.Repeat("1", 64)
	execute(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture-owner','Fixture shop')`, project)
	execute(`INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES($1,$2,100)`, recipient, project)
	execute(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key)
 VALUES($1,1,$2,'synthetic-legacy-key')`, project, originalDestination)
	execute(`UPDATE huetix_m0.projects SET current_address=$2,callback_version=1 WHERE id=$1`, project, recipient)
	execute(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES($1,100,$2,true)`, recipient, blockHash)
	execute(`INSERT INTO huetix_m0.paylinks(id,project_id,owner_username,request_id,methods,fixed_amount,details)
  VALUES($1,$2,'fixture-owner',$3,$4,$5,jsonb_build_object('format',$6::text,'reference',$7::text))`,
		linkID, project, requestID, method, fiatPrice, linkv2.Format, ref)
	originalQuote := linkv2.Quote{Currency: "JPY", Amount: "1230", Minor: "1230", Rate: "100", Method: method, USD: fiatPrice, USDPrice: "1",
		Source: "synthetic-bsc-fx", Observed: time.Now().UTC().Format(time.RFC3339Nano), Scale: 0}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	contract := linkv2.Request{Format: linkv2.Format, Mode: "custom", Destination: customDestination, SigningKey: customKey, Ticket: "fixture-verified-quote"}
	if err = linkv2.Attach(ctx, tx, linkID, project, buyer, contract, func(id, ticket string) (linkv2.Quote, error) {
		if id != project || ticket != contract.Ticket {
			return linkv2.Quote{}, linkv2.ErrQuote
		}
		return originalQuote, nil
	}); err != nil {
		t.Fatal("attach link terms:", err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	external, err := linkv2.ExternalID(ctx, db, linkID)
	if err != nil {
		t.Fatal("read link identity:", err)
	}
	var version string
	if err = db.QueryRowContext(ctx, `SELECT key_version FROM huetix_coss.link_contracts WHERE link_id=$1`, linkID).Scan(&version); err != nil {
		t.Fatal("read immutable callback version:", err)
	}
	orders := orderstore.Store{
		DB: db, CheckoutOrigin: buyer,
		Ready: func(context.Context, string) (bool, error) { return true, nil },
		Quote: func(context.Context) (orderstore.Quote, error) {
			return orderstore.Quote{RateUSDPerUSDT: "1", SourceVersion: "synthetic-usdt-usd", ObservedAt: time.Now().UTC()}, nil
		},
	}
	order, created, err := orders.CreateAuthorized(ctx, project, orderstore.Intent{ExternalOrderID: external, PriceUSD: fiatPrice},
		func(ctx context.Context, tx *sql.Tx, verified string) error {
			if verified != project {
				return orderstore.ErrInvalid
			}
			var matched string
			return tx.QueryRowContext(ctx, `UPDATE huetix_m0.paylinks SET selected_method=$3,selected_amount=$4
   WHERE (id,project_id)=($1,$2) AND (selected_method IS NULL OR (selected_method,selected_amount)=($3,$4)) RETURNING id`,
				linkID, verified, method, fiatPrice).Scan(&matched)
		})
	if err != nil || !created || order.PayableUSDT != fiatPrice {
		t.Fatalf("issue ordinary BSC invoice: %t %v", created, err)
	}
	// Reproduce finalized scanner storage without an RPC connection or funds.
	const ordinal = 3
	execute(`INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,block_hash,block_height,block_time,tx_index,global_index)
  VALUES(56,$1,$2,$3,'[]','',$4,$5,$6,$7,101,$8,0,0)`, txHash, ordinal, order.TokenContract, "0x"+strings.Repeat("6", 40),
		recipient, order.PayableRaw, blockHash, order.CreatedAt.Unix()+1)

	freeze := func(_ context.Context, event settlement.Event, order settlement.Order, secret []byte) ([]byte, error) {
		message, err := delivery.Freeze(delivery.Snapshot{
			ProjectID: order.ProjectID, TradeID: order.TradeID, OrderID: order.ExternalID, Destination: order.Callback.Destination,
			KeyRef: order.Callback.KeyRef, KeyVersion: order.Callback.KeyVersion, USD: order.PriceUSD, USDT: order.FinalUSDT, Recipient: order.Recipient,
		}, event.Key.TxHash, delivery.SigningKey{ProjectID: order.ProjectID, Ref: order.Callback.KeyRef, Version: order.Callback.KeyVersion, Secret: secret})
		return message.Body, err
	}
	worker, err := settlement.NewWorker(db, freeze)
	if err != nil {
		t.Fatal(err)
	}
	key := settlement.Key{ChainID: 56, TxHash: txHash, Ordinal: ordinal}
	eventID, err := key.ID()
	if err != nil {
		t.Fatal(err)
	}
	execute(`UPDATE huetix_m0.paylinks SET selected_amount='12.31' WHERE id=$1`, linkID)
	if _, err = worker.Process(ctx, key); !errors.Is(err, linkv2.ErrTerms) {
		t.Fatalf("mismatched terms should fail closed: %v", err)
	}
	var status string
	var effects, outbox int
	if err = db.QueryRowContext(ctx, `SELECT status,(SELECT count(*) FROM huetix_m0.payment_effects),
  (SELECT count(*) FROM huetix_m0.callback_outbox) FROM huetix_m0.orders WHERE trade_id=$1`, order.TradeID).Scan(&status, &effects, &outbox); err != nil || status != "waiting" || effects != 0 || outbox != 0 {
		t.Fatalf("term failure left partial evidence: %s/%d/%d %v", status, effects, outbox, err)
	}
	execute(`UPDATE huetix_m0.paylinks SET selected_amount=$2 WHERE id=$1`, linkID, fiatPrice)
	result, err := worker.Process(ctx, key)
	if err != nil || result.Disposition != settlement.Booked || result.TradeID != order.TradeID {
		t.Fatalf("settle fixture: %v %v", result, err)
	}
	// The public projection never copied the trade ID back in this scenario.
	// Finalization must use the issued order and selected route even so.
	retryWorker, err := settlement.NewWorker(db, freeze)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := retryWorker.Process(ctx, key)
	if err != nil || result != replay {
		t.Fatalf("stored outcome changed on replay: %v", err)
	}
	queue := delivery.PGQueue{DB: db}
	first, found, err := queue.ClaimDue(ctx, 30*time.Second)
	if err != nil || !found || first.EventID != eventID || first.Attempt != 1 || first.Message.ProjectID != project || first.Message.TradeID != order.TradeID ||
		first.Message.KeyRef != linkv2.Format || first.Message.KeyVersion != version || first.Message.Destination != customDestination {
		t.Fatalf("unexpected queued callback: %v", err)
	}
	var envelope struct {
		Payload   json.RawMessage `json:"payload"`
		Signature string          `json:"signature"`
	}
	var frozen struct {
		Version   string       `json:"version"`
		Event     string       `json:"event_id"`
		External  string       `json:"external_order_id"`
		Reference string       `json:"reference"`
		Amount    string       `json:"actual_amount"`
		Raw       string       `json:"actual_amount_raw"`
		Method    string       `json:"method"`
		Status    string       `json:"status"`
		TxID      string       `json:"txid"`
		Quote     linkv2.Quote `json:"quote"`
	}
	if json.Unmarshal(first.Message.Body, &envelope) != nil || json.Unmarshal(envelope.Payload, &frozen) != nil {
		t.Fatal("callback is not the v2 envelope")
	}
	mac := hmac.New(sha256.New, []byte(customKey))
	mac.Write([]byte(linkv2.Format + "\x00"))
	mac.Write(envelope.Payload)
	if envelope.Signature != hex.EncodeToString(mac.Sum(nil)) || frozen.Version != linkv2.Format || frozen.Event != eventID ||
		frozen.Reference != ref || frozen.External != external || frozen.Status != "paid" || frozen.Method != method || frozen.TxID != txHash {
		t.Fatal("callback changed the verified payment identity or exact signature")
	}
	if frozen.Amount != "12.3" || frozen.Raw != order.PayableRaw || frozen.Quote != originalQuote {
		t.Fatalf("callback changed original quote or amount: decimal=%q raw=%q quote_matches=%t", frozen.Amount, frozen.Raw, frozen.Quote == originalQuote)
	}
	if err = queue.Finish(ctx, first, delivery.TransportFailure, time.Second); err != nil {
		t.Fatal(err)
	}
	if ok, err := queue.Retry(ctx, project, eventID); err != nil || !ok {
		t.Fatalf("requeue same event: %v", err)
	}
	retried, found, err := queue.ClaimDue(ctx, 30*time.Second)
	if err != nil || !found || retried.EventID != eventID || retried.Attempt != 2 || !bytes.Equal(retried.Message.Body, first.Message.Body) || retried.Message.Destination != customDestination {
		t.Fatalf("retry changed the frozen message: %v", err)
	}
	if err = queue.Finish(ctx, retried, delivery.ACK, 0); err != nil {
		t.Fatal(err)
	}
	if _, found, err = queue.ClaimDue(ctx, 30*time.Second); err != nil || found {
		t.Fatalf("acknowledged callback was claimable: %v", err)
	}
	diagnostics, err := orders.ReadInvoiceDiagnostics(ctx, project, order.TradeID)
	if err != nil || diagnostics.PaymentState != "paid" || !diagnostics.BookingRecorded || diagnostics.InclusionAt == nil ||
		diagnostics.Callback == nil || diagnostics.Callback.State != "acknowledged" || diagnostics.Callback.AcknowledgedAt == nil {
		t.Fatalf("paid diagnostics do not match stored effect and delivery: %+v %v", diagnostics, err)
	}
	if err = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects),
  (SELECT count(*) FROM huetix_m0.callback_outbox)`).Scan(&effects, &outbox); err != nil || effects != 1 || outbox != 1 {
		t.Fatalf("not exactly one effect and one outbox record: %d/%d %v", effects, outbox, err)
	}
}

func payLinkSettlementPostgres(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("HUETIX_SIMPLE_M0_TEST_DSN")
	if dsn == "" {
		t.Skip("set a disposable local PostgreSQL DSN")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test database DSN")
	}
	admin := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { admin.Close() })
	var nonce [8]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	cfg.Database = "hx_paylink_settlement_" + hex.EncodeToString(nonce[:])
	dbName := pgx.Identifier{cfg.Database}.Sanitize()
	if _, err = admin.ExecContext(ctx, "CREATE DATABASE "+dbName); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err = admin.ExecContext(cleanup, "DROP DATABASE "+dbName); err != nil {
			t.Error(err)
		}
	})
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { db.Close() })
	return db
}
