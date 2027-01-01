package scanner

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

const scopeFixtureUSDC = "0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d"

func TestDisposablePGContractScope(t *testing.T) {
	dsn := os.Getenv("HUETIX_R4_SCOPE_DISPOSABLE_PG")
	if dsn == "" {
		t.Skip("dedicated temporary PostgreSQL 18.6 not configured")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var disposable bool
	err = db.QueryRowContext(ctx, `SELECT current_database()='huetix_scanner_contract_scope'
             AND current_setting('server_version_num')='180006' AND inet_server_addr() IS NULL
             AND current_setting('listen_addresses')='' AND to_regnamespace('huetix_m0') IS NULL`).Scan(&disposable)
	if err != nil || !disposable {
		t.Fatal("expected a virgin Unix-socket-only PostgreSQL 18.6 test database", err)
	}
	write := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	facts := func(statement string, args ...any) string {
		t.Helper()
		var fact string
		if err := db.QueryRowContext(ctx, statement, args...).Scan(&fact); err != nil {
			t.Fatal(err)
		}
		return fact
	}
	write(`CREATE SCHEMA huetix_m0; CREATE TABLE huetix_m0.recipients(address text PRIMARY KEY,project_id text NOT NULL,start_height bigint)`)
	write(SchemaSQL)
	p := PGStore{DB: db}
	write(`INSERT INTO huetix_m0.recipients VALUES($1,'legacy-and-usdc-a',11),($2,'legacy-and-usdc-b',11)`, a, b)
	write(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES($1,20,$2,true),($3,20,$2,true)`, a, hd(20).Hash, b)
	insertOccurrence := func(tx, contract, recipient, state string, ordinal, height uint64) {
		t.Helper()
		write(`INSERT INTO huetix_m0.inbox(chain_id,tx_hash,ordinal,contract,topics,data,sender,recipient,raw_amount,block_hash,block_height,block_time,tx_index,global_index,state)
           VALUES (56,$1,$2,$3,'[]'::jsonb,$4,$5,$6,'123',$7,$8,$9,2,$2,$10)`,
			tx, ordinal, contract, logAt(height, ordinal, recipient).Data, b, recipient, hd(height).Hash, height, hd(height).Time, state)
	}
	const inboxFact = `SELECT to_jsonb(i)::text FROM huetix_m0.inbox i WHERE (chain_id,tx_hash,ordinal)=(56,$1,$2)`
	const cursorFact = `SELECT to_jsonb(c)::text FROM huetix_m0.scan_cursors c WHERE recipient=$1`
	crossTx := hd(901).Hash
	otherUSDT := hd(902).Hash
	insertOccurrence(crossTx, scopeFixtureUSDC, a, "usdc_recorded", 3, 21)
	insertOccurrence(otherUSDT, USDT, a, "pending", 1, 20)

	t.Run("USDC canonical ownership cannot latch either cursor or commit a partial USDT range", func(t *testing.T) {
		saved := facts(inboxFact, crossTx, 3)
		priorUSDT := facts(inboxFact, otherUSDT, 1)
		currentA, currentB := facts(cursorFact, a), facts(cursorFact, b)
		conflictLog := logAt(21, 3, a)
		conflictLog.Tx = crossTx
		loc, err := observed(conflictLog, map[string]bool{a: true}, 21, 22)
		if err != nil {
			t.Fatal(err)
		}
		collision := loc.event
		collision.Ordinal, collision.BlockTime = 3, hd(21).Time
		earlier := collision
		earlier.TxHash = hd(999).Hash
		for _, writeRange := range []func() error{
			func() error {
				return p.CommitRange(ctx, []Cursor{{a, 20, hd(20).Hash}}, hd(22), []Event{earlier, collision})
			},
			func() error {
				return p.commitAdmissionRange(ctx, []Cursor{{a, 20, hd(20).Hash}}, hd(22), []Event{earlier, collision})
			},
		} {
			if err := writeRange(); !errors.Is(err, ErrInvalid) || errors.Is(err, ErrFinality) {
				t.Fatal("cross-asset conflict did not fail without a durable halt", err)
			}
			if facts(inboxFact, crossTx, 3) != saved || facts(inboxFact, otherUSDT, 1) != priorUSDT ||
				facts(cursorFact, a) != currentA || facts(cursorFact, b) != currentB {
				t.Fatal("cross-asset conflict changed canonical evidence or cursor")
			}
			if facts(`SELECT count(*)::text FROM huetix_m0.inbox WHERE tx_hash=$1`, earlier.TxHash) != "0" ||
				facts(`SELECT count(*)::text FROM huetix_m0.scan_incidents`) != "0" {
				t.Fatal("cross-asset conflict permitted a partial insert or stock incident")
			}
		}
		// A later complete, nonconflicting range can still advance. The
		// earlier rollback did not latch the USDT lane permanently.
		if err := p.CommitRange(ctx, []Cursor{{a, 20, hd(20).Hash}}, hd(22), []Event{earlier}); err != nil {
			t.Fatal(err)
		}
		if got := facts(`SELECT height::text FROM huetix_m0.scan_cursors WHERE recipient=$1 AND NOT incident`, a); got != "22" {
			t.Fatal(got)
		}
	})
	t.Run("header contradiction quarantines same-recipient USDT only", func(t *testing.T) {
		q := hd(903).Hash
		insertOccurrence(q, USDT, b, "pending", 1, 20)
		insertOccurrence(q, USDT, b, "settled", 2, 19)
		insertOccurrence(q, scopeFixtureUSDC, b, "usdc_recorded", 3, 20)
		insertOccurrence(q, scopeFixtureUSDC, b, "pending", 4, 19)
		insertOccurrence(q, USDT, b, "pending", 5, 21)
		isolated := []string{facts(inboxFact, q, 3), facts(inboxFact, q, 4), facts(inboxFact, q, 5), facts(inboxFact, otherUSDT, 1), facts(cursorFact, a)}
		h := hd(20)
		h.Hash = hd(120).Hash
		if err := p.Halt(ctx, []Cursor{{b, 20, hd(20).Hash}}, h); err != nil {
			t.Fatal(err)
		}
		result := []string{facts(inboxFact, q, 3), facts(inboxFact, q, 4), facts(inboxFact, q, 5), facts(inboxFact, otherUSDT, 1), facts(cursorFact, a)}
		for i, v := range isolated {
			if v != result[i] {
				t.Fatalf("unrelated finalized evidence changed at position %d", i)
			}
		}
		for ordinal, want := range map[int]string{1: "incident", 2: "settled"} {
			got := facts(`SELECT state FROM huetix_m0.inbox WHERE tx_hash=$1 AND ordinal=$2 AND incident`, q, ordinal)
			if got != want {
				t.Fatal(ordinal, got, want)
			}
		}
		if !strings.Contains(facts(cursorFact, b), `"incident": true`) ||
			facts(`SELECT count(*)::text FROM huetix_m0.scan_incidents WHERE recipient=$1 AND kind='finalized_header_changed'`, b) != "1" {
			t.Fatal("stock USDT header incident was not retained")
		}
	})
}
