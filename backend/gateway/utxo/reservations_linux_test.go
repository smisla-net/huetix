//go:build linux

package utxo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const witnessNetwork = "bitcoin:regtest"

func witnessInvoice() Invoice {
	return Invoice{
		Network: witnessNetwork, Script: "0014" + strings.Repeat("f", 40), Atoms: 559,
		Trade: strings.Repeat("Q", 18), Project: "prj_" + strings.Repeat("a", 32),
		External: "demo-order-reservation",
	}
}

func witnessFixture(t *testing.T) (string, *Reservations) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "witness")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	format := reservationFormat(witnessNetwork)
	if err := os.WriteFile(filepath.Join(dir, reservationFormatFile), []byte(format), 0600); err != nil {
		t.Fatal(err)
	}
	f, dirID, err := openReservationDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	formatID, err := readReservationFile(f, reservationFormatFile, format, 0600)
	if err != nil {
		t.Fatal(err)
	}
	return dir, &Reservations{directory: dir, network: witnessNetwork, format: format, dirID: dirID, formatID: formatID}
}

func TestReservationWitnessRejectsReuse(t *testing.T) {
	dir, witness := witnessFixture(t)
	ctx := context.Background()
	invoice := witnessInvoice()
	name, payload, err := reservationReceipt(witnessNetwork, invoice)
	if err != nil {
		t.Fatal(err)
	}
	if err := witness.Reserve(ctx, invoice); err != nil {
		t.Fatal(err)
	}

	different := invoice
	different.External = "another-order"
	sameName, otherPayload, err := reservationReceipt(witnessNetwork, different)
	if err != nil || sameName != name || otherPayload == payload {
		t.Fatalf("reservation key must be shared and order commitment must differ: %v", err)
	}
	if err := witness.Reserve(ctx, different); !errors.Is(err, ErrReservationsUnavailable) {
		t.Fatalf("duplicate reservation returned %v", err)
	}
	file, _, err := openReservationDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := readReservationFile(file, name, payload, 0400); err != nil {
		t.Fatal("duplicate changed original receipt")
	}
	if err := auditReservationEntries(ctx, file, 1); err != nil {
		t.Fatalf("unexpected files left by duplicate: %v", err)
	}
	different.Atoms++
	if err := witness.Reserve(ctx, different); !errors.Is(err, ErrReservationsUnavailable) {
		t.Fatalf("issuance resumed without reconciling duplicate: %v", err)
	}
}

func TestReservationWitnessRefusesUnsafePaths(t *testing.T) {
	dir, original := witnessFixture(t)
	link := filepath.Join(filepath.Dir(dir), "symlink")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if f, _, err := openReservationDirectory(link); !errors.Is(err, ErrReservationsUnavailable) {
		f.Close()
		t.Fatalf("accepted symlink directory: %v", err)
	}
	if err := os.Chmod(filepath.Dir(dir), 0770); err != nil {
		t.Fatal(err)
	}
	if f, _, err := openReservationDirectory(dir); !errors.Is(err, ErrReservationsUnavailable) {
		f.Close()
		t.Fatalf("accepted group-writable ancestor: %v", err)
	}
	if err := os.Chmod(filepath.Dir(dir), 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, reservationFormatFile)
	if err := os.Rename(marker, filepath.Join(filepath.Dir(dir), "prior-format")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte(original.format), 0600); err != nil {
		t.Fatal(err)
	}
	if err := original.Reserve(context.Background(), witnessInvoice()); !errors.Is(err, ErrReservationsUnavailable) {
		t.Fatalf("accepted replacement marker: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, mustWitnessName(t, witnessInvoice()))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wrote receipt after marker replacement: %v", err)
	}
}

func mustWitnessName(t *testing.T, invoice Invoice) string {
	t.Helper()
	name, _, err := reservationReceipt(witnessNetwork, invoice)
	if err != nil {
		t.Fatal(err)
	}
	return name
}

func TestReservationWitnessPostgres(t *testing.T) {
	if os.Getenv("HUETIX_BITCOIN_DISPOSABLE") != "regtest-installed" {
		t.Skip("requires disposable PostgreSQL with the current schema")
	}
	if os.Geteuid() != 65534 {
		t.Fatal("run as the isolated fixture UID")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	db := openBitcoinFixtureDB(t, ctx, btcFixtureRuntime)
	dir, fixture := witnessFixture(t)

	// With a populated fixture, preserve its existing independent receipts.
	// Preparing these is test setup only. The application cannot backfill them.
	rows, err := db.QueryContext(ctx, `SELECT script,atoms,trade_id,project_id,external_order_id
 FROM huetix_utxo.invoices WHERE network=$1`, witnessNetwork)
	if err != nil {
		t.Fatal(err)
	}
	var invoices []Invoice
	for rows.Next() {
		i := Invoice{Network: witnessNetwork}
		if err := rows.Scan(&i.Script, &i.Atoms, &i.Trade, &i.Project, &i.External); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		invoices = append(invoices, i)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	for _, i := range invoices {
		if err := fixture.Reserve(ctx, i); err != nil {
			t.Fatal(err)
		}
	}
	guard, err := OpenReservations(ctx, db, dir, witnessNetwork)
	if err != nil {
		t.Fatalf("matching SQL and receipt volume refused: %v", err)
	}
	if len(invoices) != 0 {
		missing := filepath.Join(dir, mustWitnessName(t, invoices[0]))
		parked := filepath.Join(filepath.Dir(dir), "parked")
		if err := os.Rename(missing, parked); err != nil {
			t.Fatal(err)
		}
		if got, err := OpenReservations(ctx, db, dir, witnessNetwork); got != nil || !errors.Is(err, ErrReservationsUnavailable) {
			t.Fatalf("accepted missing receipt: %v", err)
		}
		if err := os.Rename(parked, missing); err != nil {
			t.Fatal(err)
		}
	}
	if err := guard.Reserve(ctx, witnessInvoice()); err != nil {
		t.Fatal(err)
	}
	if got, err := OpenReservations(ctx, db, dir, witnessNetwork); got != nil || !errors.Is(err, ErrReservationsUnavailable) {
		t.Fatalf("accepted independent receipt with no corresponding SQL invoice: %v", err)
	}
}
