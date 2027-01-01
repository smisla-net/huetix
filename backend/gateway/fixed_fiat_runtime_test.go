package gateway

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"io"
	"regexp"
	"strings"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/database"
)

func TestFixedFiatRuntimeRejectsUnpinnedCatalog(t *testing.T) {
	known := sha256.Sum256([]byte("synthetic-known-canonical-catalog"))
	other := sha256.Sum256([]byte("synthetic-different-collation-body"))
	tests := []struct {
		name             string
		profile          FixedFiatRuntimeProfile
		pinned, measured [sha256.Size]byte
		writer, pass     bool
	}{
		{"known read-drain", FixedFiatRuntimeReadDrain, known, known, false, true},
		{"known manual RUB without issuance", FixedFiatRuntimeManual, known, known, false, true},
		{"manual RUB with scoped SQL grant", FixedFiatRuntimeManual, known, known, true, true},
		{"unmeasured", FixedFiatRuntimeReadDrain, known, [32]byte{}, false, false},
		{"missing independent pin", FixedFiatRuntimeManual, [32]byte{}, [32]byte{}, false, false},
		{"different schema on identical ledger", FixedFiatRuntimeManual, known, other, true, false},
		{"invalid read-drain writer", FixedFiatRuntimeReadDrain, known, known, true, false},
		{"legacy v19 not selected here", 19, known, known, false, false},
		{"legacy v18 not selected here", 18, known, known, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := qualifyFixedFiatRuntimeSnapshot(FixedFiatRuntimePin{Profile: tc.profile, CatalogSHA256: tc.pinned}, tc.measured, tc.writer)
			if tc.pass {
				if err != nil || got.Profile != tc.profile || got.WriterCapability != tc.writer {
					t.Fatal("wrong attestation result")
				}
				return
			}
			if got != (FixedFiatRuntimeState{}) || !errors.Is(err, errFixedFiatRuntimeUnattested) {
				t.Fatal("inadmissible scope/digest escaped attestation")
			}
		})
	}
}

func TestFixedFiatRuntimeRejectsIncorrectLedgerTailBeforeIOroutines(t *testing.T) {
	const setupSQL = "CREATE TABLE named_fixture (id integer)"
	steps := make([]database.Step, 21)
	for i := range steps {
		steps[i] = database.Step{Name: "not-a-stock-profile", DDL: setupSQL}
	}
	// The real old tail is a prerequisite; it is not enough to admit a
	// renamed tail or a byte-changed successor on a trusted caller's slice.
	steps[18] = FixedFiatOffMigration()
	steps[19] = database.Step{Name: "fixed-fiat-read-drain-v1", DDL: setupSQL}
	steps[20] = database.Step{Name: "fixed-fiat-manual-rub-issuer-v1", DDL: setupSQL}
	for _, tc := range []struct {
		scope  FixedFiatRuntimeProfile
		ledger []database.Step
	}{
		{FixedFiatRuntimeReadDrain, steps[:18]}, {FixedFiatRuntimeReadDrain, steps[:19]}, {FixedFiatRuntimeManual, steps[:20]},
		{FixedFiatRuntimeReadDrain, steps[:20]}, {FixedFiatRuntimeManual, steps},
		{18, steps[:18]}, {19, steps[:19]},
	} {
		if got, ok := fixedFiatRuntimeLedger(tc.scope, tc.ledger); ok || got != "" {
			t.Fatal("inexact ledger tail accepted")
		}
	}
}

// This client-only injected driver proves the snapshot is read-only and no
// untyped/NULL response or grant can bypass it. It does not prove PostgreSQL
// catalog semantics or install an expected release fingerprint.
func TestFixedFiatRuntimeReadsOneReadOnlyCatalogSnapshot(t *testing.T) {
	digest := sha256.Sum256([]byte("measured-test-only"))
	hexhash := hex.EncodeToString(digest[:])
	for _, tc := range []struct {
		name           string
		version        FixedFiatRuntimeProfile
		guards, writer bool
		digest         driver.Value
		pass           bool
	}{
		{"read drain", FixedFiatRuntimeReadDrain, true, false, hexhash, true},
		{"manual OFF", FixedFiatRuntimeManual, true, false, hexhash, true},
		{"manual signed SQL grant", FixedFiatRuntimeManual, true, true, hexhash, true},
		{"ACL drift", FixedFiatRuntimeManual, false, true, hexhash, false},
		{"read drain unexpectedly executable", FixedFiatRuntimeReadDrain, true, true, hexhash, false},
		{"unmeasured catalog", FixedFiatRuntimeManual, true, false, nil, false},
		{"noncanonical digest", FixedFiatRuntimeManual, true, false, strings.ToUpper(hexhash), false},
		{"zero digest", FixedFiatRuntimeManual, true, false, strings.Repeat("0", 64), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &fixedFiatRuntimeSnapshotDriver{t: t, version: tc.version, row: []driver.Value{tc.guards, tc.writer, tc.digest}}
			db := sql.OpenDB(d)
			defer db.Close()
			got, writer, err := readFixedFiatRuntimeCatalog(t.Context(), db, tc.version, "[]")
			if d.begins != 1 || d.settings != 1 || d.queries != 1 || d.rollbacks != 1 || d.open {
				t.Fatal("unexpected read transaction behavior")
			}
			if tc.pass {
				if err != nil || got != digest || writer != tc.writer {
					t.Fatal("known snapshot lost")
				}
			} else if !errors.Is(err, errFixedFiatRuntimeUnattested) || got != ([32]byte{}) || writer {
				t.Fatal("unqualified catalog leaked through")
			}
		})
	}
}

// This proves the production transaction and query order, not physical
// PostgreSQL or the separate operator write. The unchanged default case above
// intentionally sees only its original two-argument core query.
func TestFixedFiatRuntimeProjectInvoiceHookUsesOnlyQualifiedSnapshotOID(t *testing.T) {
	const exactOID = int64(41001)
	var digest [sha256.Size]byte
	if _, err := hex.Decode(digest[:], []byte(FixedFiatManualCommonCatalogSHA256)); err != nil {
		t.Fatal("published Installed core pin not parseable")
	}
	steps := append(EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true),
		USDCPreviewDebtMigration(), FixedFiatOffMigration(), FixedFiatReadDrainMigration(),
		FixedFiatManualIssueMigration(), FixedFiatManualCommonMigration())
	for _, tc := range []struct {
		name                string
		oid                 int64
		accepted, coreMatch bool
		wrongReleasePin     bool
		wantQueries         int
		want                bool
	}{
		{"exact hook", exactOID, true, true, false, 1, true},
		{"expected required hook missing", 0, true, true, false, 0, false},
		{"named drift refused before core", exactOID, false, true, false, 0, false},
		{"other catalog drift still refused", exactOID, true, false, false, 1, false},
		{"arbitrary publication pin refused before query", exactOID, true, true, true, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pin := FixedFiatRuntimePin{Profile: FixedFiatRuntimeManualCommon, CatalogSHA256: digest, RequireProjectInvoiceCreatedHook: true}
			if tc.wrongReleasePin {
				pin.CatalogSHA256[0] ^= 1
			}
			gotHash := FixedFiatManualCommonCatalogSHA256
			if !tc.coreMatch {
				gotHash = strings.Repeat("a", sha256.Size*2)
			}
			ledger, ok := fixedFiatRuntimeLedger(FixedFiatRuntimeManualCommon, steps)
			if !ok {
				t.Fatal("expected compiled Installed migration prefix")
			}
			d := &fixedFiatRuntimeSnapshotDriver{t: t, version: FixedFiatRuntimeManualCommon,
				row: []driver.Value{true, false, gotHash}, hook: []driver.Value{tc.oid, tc.accepted}, ledger: ledger}
			db := sql.OpenDB(d)
			defer db.Close()
			got, err := CheckFixedFiatRuntime(t.Context(), db, steps, pin)
			if tc.want {
				if err != nil || got.Profile != FixedFiatRuntimeManualCommon || got.WriterCapability {
					t.Fatal("qualified snapshot did not preserve original Installed state")
				}
			} else if got != (FixedFiatRuntimeState{}) || !errors.Is(err, errFixedFiatRuntimeUnattested) {
				t.Fatal("unqualified optional profile accepted")
			}
			if tc.wrongReleasePin {
				if d.begins+d.settings+d.hookQueries+d.queries+d.rollbacks != 0 {
					t.Fatal("arbitrary project notification pin was not rejected before database access")
				}
				return
			}
			if d.begins != 1 || d.settings != 1 || d.hookQueries != 2 || d.queries != tc.wantQueries || d.rollbacks != 1 || d.open {
				t.Fatal("expected one bounded read-only role, hook and catalog snapshot")
			}
		})
	}
}

// The selected UTXO catalog guard and the base fingerprint must be one
// statement, including when the independent Telegram invoice hook is selected.
// Physical PostgreSQL is needed separately to prove catalog predicates.
func TestFixedFiatRuntimeUTXOHookRequiresQualifiedRegistry(t *testing.T) {
	var digest [sha256.Size]byte
	if _, err := hex.Decode(digest[:], []byte(FixedFiatManualCommonCatalogSHA256)); err != nil {
		t.Fatal(err)
	}
	steps := append(EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true),
		USDCPreviewDebtMigration(), FixedFiatOffMigration(), FixedFiatReadDrainMigration(),
		FixedFiatManualIssueMigration(), FixedFiatManualCommonMigration())
	ledger, ok := fixedFiatRuntimeLedger(FixedFiatRuntimeManualCommon, steps)
	if !ok {
		t.Fatal("expected compiled Installed migration prefix")
	}
	for _, tc := range []struct {
		name                               string
		invoice, utxo, coreMatch, backfill bool
		want                               bool
	}{
		{"UTXO only", false, true, true, true, true},
		{"UTXO with invoice capture", true, true, true, true, true},
		{"missing or drifted UTXO hook", true, false, true, true, false},
		{"drifted core", false, true, false, true, false},
		{"incomplete backfill", false, true, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pin := FixedFiatRuntimePin{Profile: FixedFiatRuntimeManualCommon, CatalogSHA256: digest,
				RequireProjectInvoiceCreatedHook: tc.invoice, RequireUTXOHook: true}
			d := &fixedFiatRuntimeSnapshotDriver{t: t, version: pin.Profile, ledger: ledger,
				utxo: true, backfill: tc.backfill}
			if tc.invoice {
				d.hook = []driver.Value{int64(41003), true}
			}
			if tc.utxo {
				hash := FixedFiatManualCommonCatalogSHA256
				if !tc.coreMatch {
					hash = strings.Repeat("c", sha256.Size*2)
				}
				d.row = []driver.Value{true, false, hash}
			}
			db := sql.OpenDB(d)
			defer db.Close()
			got, err := CheckFixedFiatRuntime(t.Context(), db, steps, pin)
			if tc.want {
				if err != nil || got != (FixedFiatRuntimeState{Profile: pin.Profile}) {
					t.Fatal("qualified UTXO hook changed core admission")
				}
			} else if got != (FixedFiatRuntimeState{}) || !errors.Is(err, errFixedFiatRuntimeUnattested) {
				t.Fatal("invalid UTXO installation accepted")
			}
			if d.begins != 1 || d.settings != 1 || d.queries != 1 || d.rollbacks != 1 || d.open ||
				(d.backfillQueries == 1) != (tc.utxo && tc.coreMatch) {
				t.Fatal("backfill or catalog measured outside the startup snapshot")
			}
		})
	}
}

// This client-only check does not create a temporary object or run the
// protected query. A marked PostgreSQL witness checks the actual inherited
// session path and final catalog resolution without adding temp privileges.
func TestFixedFiatRuntimeDoesNotResolveSessionCatalogs(t *testing.T) {
	if fixedFiatRuntimeCatalogPath != "SET LOCAL search_path TO pg_catalog, pg_temp" {
		t.Fatal("catalog path could implicitly put a temporary namespace first")
	}
	catalogName := regexp.MustCompile(`(?i)\b(?:FROM|JOIN)\s+(pg_[a-z_][a-z_0-9]*(?:\.[a-z_][a-z_0-9]*)?)\b`)
	for _, name := range catalogName.FindAllStringSubmatch(fixedFiatRuntimeCatalogSQL, -1) {
		if !strings.HasPrefix(name[1], "pg_catalog.") {
			t.Fatal("catalog relation could bind to a name outside pg_catalog")
		}
	}
	for _, sql := range []string{
		"FROM pg_catalog.pg_namespace", "JOIN pg_catalog.pg_attribute",
		"JOIN pg_catalog.pg_trigger", "FROM pg_catalog.pg_constraint",
		"FROM pg_catalog.pg_rewrite", "NOT relhasrules",
		"g.tgenabled AS enabled", "AND EXISTS (SELECT FROM tracked_tables t WHERE t.oid IN (k.conrelid,k.confrelid))",
		"g.enabled<>'O'", "g.constraint_oid=k.oid)<>4",
		"'fk_internal_triggers'", "g.tgisinternal",
		"::pg_catalog.regtype", "::pg_catalog.jsonb",
	} {
		if !strings.Contains(fixedFiatRuntimeCatalogSQL, sql) {
			t.Fatal("required explicit catalog or foreign-key witness missing")
		}
	}
}

type fixedFiatRuntimeSnapshotDriver struct {
	t                                    *testing.T
	version                              FixedFiatRuntimeProfile
	row, hook                            []driver.Value
	ledger                               string
	hookQueries                          int
	utxo, backfill                       bool
	backfillQueries                      int
	open                                 bool
	begins, settings, queries, rollbacks int
}

func (d *fixedFiatRuntimeSnapshotDriver) Connect(context.Context) (driver.Conn, error) { return d, nil }
func (d *fixedFiatRuntimeSnapshotDriver) Driver() driver.Driver                        { return d }
func (d *fixedFiatRuntimeSnapshotDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("unexpected Open")
}
func (d *fixedFiatRuntimeSnapshotDriver) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected Prepare")
}
func (d *fixedFiatRuntimeSnapshotDriver) Close() error { return nil }
func (d *fixedFiatRuntimeSnapshotDriver) Begin() (driver.Tx, error) {
	return nil, errors.New("unexpected Begin")
}
func (d *fixedFiatRuntimeSnapshotDriver) BeginTx(_ context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if d.open || !opts.ReadOnly || opts.Isolation != driver.IsolationLevel(sql.LevelRepeatableRead) {
		d.t.Fatal("not a read-only snapshot")
	}
	d.begins++
	d.open = true
	return d, nil
}
func (d *fixedFiatRuntimeSnapshotDriver) Commit() error {
	d.t.Fatal("attestation should only roll back a read-only transaction")
	return errors.New("unexpected Commit")
}
func (d *fixedFiatRuntimeSnapshotDriver) Rollback() error {
	if !d.open {
		d.t.Fatal("missing transaction")
	}
	d.rollbacks++
	d.open = false
	return nil
}
func (d *fixedFiatRuntimeSnapshotDriver) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if !d.open || d.settings != 0 || q != "SET LOCAL search_path TO pg_catalog, pg_temp" || len(args) != 0 {
		d.t.Fatal("unexpected SQL statement")
	}
	d.settings++
	return driver.RowsAffected(0), nil
}
func (d *fixedFiatRuntimeSnapshotDriver) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if !d.open || d.settings != 1 {
		d.t.Fatal("unverified catalog query outside the read-only snapshot")
	}
	const role = "fixture_installed_runtime"
	switch {
	case d.hook != nil && d.hookQueries == 0:
		if q != "SELECT current_user::pg_catalog.text" || len(args) != 0 {
			d.t.Fatal("role not resolved through the same current database peer")
		}
		d.hookQueries++
		return &fixedFiatRuntimeSnapshotRows{values: []driver.Value{role}, columns: []string{"current_user"}}, nil
	case d.hook != nil && d.hookQueries == 1:
		if !strings.Contains(q, "tgname='project_notification_order'") || len(args) != 2 ||
			args[0].Value != role || args[1].Value != "9cc84f26c41c202eab4bfec7e66b0ae2b9e5dde71eb35d6fc0207103b19f635a" {
			d.t.Fatal("optional trigger guard must use the exact sealed body and current peer")
		}
		d.hookQueries++
		return &fixedFiatRuntimeSnapshotRows{values: d.hook, columns: []string{"oid", "accepted"}}, nil
	case d.utxo && d.queries == 1:
		if d.backfillQueries != 0 || len(args) != 0 ||
			!strings.Contains(q, "FROM huetix_m0.orders o") || !strings.Contains(q, "FROM huetix_utxo.identities i") {
			d.t.Fatal("unexpected UTXO backfill witness")
		}
		d.backfillQueries++
		return &fixedFiatRuntimeSnapshotRows{values: []driver.Value{d.backfill}, columns: []string{"complete"}}, nil
	case d.utxo:
		if len(args) < 3 || args[0].Value != int64(d.version) || args[1].Value != d.ledger ||
			!strings.HasPrefix(q, "WITH utxo_identity_hook AS MATERIALIZED (") ||
			!strings.Contains(q, "g.oid::pg_catalog.int8 <> (SELECT oid FROM utxo_identity_hook)") ||
			!strings.HasSuffix(q, "WHERE EXISTS (SELECT FROM utxo_identity_hook)") {
			d.t.Fatal("core did not require the registry guard and exclude only its qualified OID")
		}
		bodyIndex, bodyPlaceholder := 2, "$3::pg_catalog.text"
		if d.hook != nil {
			bodyIndex, bodyPlaceholder = 3, "$4::pg_catalog.text"
			if len(args) != 4 || args[2].Value != d.hook[0] || !strings.Contains(q, "g.oid::pg_catalog.int8 <> $3::pg_catalog.int8") {
				d.t.Fatal("core did not exclude the selected invoice hook OID")
			}
		}
		const body = "\nBEGIN\n INSERT INTO huetix_utxo.identities VALUES (NEW.trade_id,NEW.project_id,NEW.external_order_id,'existing');\n RETURN NULL;\nEND\n"
		if len(args) != bodyIndex+1 || args[bodyIndex].Value != body || !strings.Contains(q, "p.prosrc="+bodyPlaceholder) {
			d.t.Fatal("registry guard is not bound to the installed function body")
		}
	case d.hook != nil:
		const rows = "FROM tracked_tables t JOIN pg_catalog.pg_trigger g ON t.oid=g.tgrelid WHERE NOT g.tgisinternal"
		const exact = " AND g.oid::pg_catalog.int8 <> $3::pg_catalog.int8"
		if strings.Count(fixedFiatRuntimeCatalogSQL, rows) != 1 || q != strings.Replace(fixedFiatRuntimeCatalogSQL, rows, rows+exact, 1) ||
			len(args) != 3 || args[0].Value != int64(d.version) || args[1].Value != d.ledger || args[2].Value != d.hook[0] {
			d.t.Fatal("core witness did not exclude only the exact snapshot OID")
		}
	default:
		if q != fixedFiatRuntimeCatalogSQL || len(args) != 2 || args[0].Value != int64(d.version) || args[1].Value != "[]" {
			d.t.Fatal("unverified default catalog query")
		}
	}
	d.queries++
	return &fixedFiatRuntimeSnapshotRows{values: d.row}, nil
}

type fixedFiatRuntimeSnapshotRows struct {
	values  []driver.Value
	columns []string
}

func (r *fixedFiatRuntimeSnapshotRows) Columns() []string {
	if r.columns != nil {
		return r.columns
	}
	return []string{"ok", "writer", "catalog_sha256"}
}
func (r *fixedFiatRuntimeSnapshotRows) Close() error { return nil }
func (r *fixedFiatRuntimeSnapshotRows) Next(d []driver.Value) error {
	if r.values == nil {
		return io.EOF
	}
	copy(d, r.values)
	r.values = nil
	return nil
}
