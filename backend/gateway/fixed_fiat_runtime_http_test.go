package gateway

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"golang.org/x/crypto/bcrypt"
)

const fixedFiatHTTPBridgeOrigin = "https://pay.example.org"

// The restricted client test driver witnesses public admission through the
// actual catalog Check entry point. It does not assert live PG semantics.
type fixedFiatHTTPBridgeDriver struct {
	*fixedFiatRuntimeSnapshotDriver
	ledger string
}

func (d *fixedFiatHTTPBridgeDriver) Connect(context.Context) (driver.Conn, error) {
	return d, nil
}

func (d *fixedFiatHTTPBridgeDriver) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if len(args) != 2 || args[1].Value != d.ledger || d.ledger == "[]" {
		d.t.Fatal("bridge supplied an unexpected ledger")
	}
	return d.fixedFiatRuntimeSnapshotDriver.QueryContext(ctx, query, []driver.NamedValue{
		args[0], {Ordinal: 2, Value: "[]"},
	})
}

func TestFixedFiatRuntimeHTTPAdmissionSealsStockHandleAndProfile(t *testing.T) {
	digest := sha256.Sum256([]byte("synthetic-bridge-catalog-not-release"))
	policy := fixedFiatHTTPBridgePolicy(t)
	for _, tc := range []struct {
		name    string
		profile FixedFiatRuntimeProfile
		grant   bool
		drift   bool
		pass    bool
	}{
		{"read-drain", FixedFiatRuntimeReadDrain, false, false, true},
		{"manual-grant-absent", FixedFiatRuntimeManual, false, false, true},
		{"manual-narrow-grant", FixedFiatRuntimeManual, true, false, true},
		{"read-drain-wider-grant", FixedFiatRuntimeReadDrain, true, false, false},
		{"catalog-mismatch", FixedFiatRuntimeManual, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := make([]database.Step, 18, int(tc.profile))
			for i := range steps {
				steps[i] = database.Step{Name: "synthetic-old-profile-entry", DDL: "test-only-ledger-bytes"}
			}
			steps = append(steps, FixedFiatOffMigration(), FixedFiatReadDrainMigration())
			if tc.profile == FixedFiatRuntimeManual {
				steps = append(steps, FixedFiatManualIssueMigration())
			}
			ledger, ok := fixedFiatRuntimeLedger(tc.profile, steps)
			if !ok {
				t.Fatal("expected exact migration tail lost")
			}
			rowDigest := hex.EncodeToString(digest[:])
			if tc.drift {
				rowDigest = strings.Repeat("e", 64)
			}
			witness := &fixedFiatRuntimeSnapshotDriver{t: t, version: tc.profile,
				row: []driver.Value{true, tc.grant, rowDigest}}
			db := sql.OpenDB(&fixedFiatHTTPBridgeDriver{fixedFiatRuntimeSnapshotDriver: witness, ledger: ledger})
			defer db.Close()
			a, err := AdmitFixedFiatRuntimeHTTP(t.Context(), db, steps, FixedFiatRuntimePin{Profile: tc.profile, CatalogSHA256: digest})
			if witness.begins != 1 || witness.settings != 1 || witness.queries != 1 || witness.rollbacks != 1 || witness.open {
				t.Fatal("catalog admission was not exactly one bounded read-only snapshot")
			}
			if !tc.pass {
				if a != nil || !errors.Is(err, errFixedFiatRuntimeUnattested) {
					t.Fatal("unattested snapshot awarded an HTTP admission")
				}
				return
			}
			if err != nil || a == nil || a.State() != (FixedFiatRuntimeState{Profile: tc.profile, WriterCapability: tc.grant}) {
				t.Fatal("a qualified profile was lost")
			}
			stateCopy := a.State()
			stateCopy.WriterCapability = !tc.grant
			if a.State().WriterCapability == stateCopy.WriterCapability {
				t.Fatal("changing a public state copy changed admission")
			}
			stock := PaymentServices{TONCatalog: true, Ready: func(context.Context, string) (bool, error) { return false, nil }}
			got, err := a.Bind(db, fixedFiatHTTPBridgeOrigin, stock, nil)
			if err != nil || !got.TONCatalog || got.Ready == nil || !got.fixedFiatRead || got.manualRUBCreate != nil ||
				!got.fixedFiatReadTarget.matches(db, fixedFiatHTTPBridgeOrigin) ||
				stock.fixedFiatRead || stock.fixedFiatReadTarget != nil || stock.manualRUBCreate != nil {
				t.Fatal("ordinary services or read-only OFF selection changed")
			}
			got, err = a.Bind(db, fixedFiatHTTPBridgeOrigin, stock, &policy)
			if !tc.grant {
				if !errors.Is(err, errFixedFiatRuntimeUnattested) || got.fixedFiatRead || got.fixedFiatReadTarget != nil || got.manualRUBCreate != nil {
					t.Fatal("writer was selected in a read-only profile")
				}
				return
			}
			m := got.manualRUBCreate
			if err != nil || !got.fixedFiatRead || !got.fixedFiatReadTarget.matches(db, fixedFiatHTTPBridgeOrigin) || m == nil || m.db != db || m.checkoutOrigin != fixedFiatHTTPBridgeOrigin || m.policy != policy {
				t.Fatal("scoped read and protected policy did not reach the stock HTTP binder")
			}
		})
	}
}

func TestFixedFiatRuntimeHTTPRejectsUnselectedOrMismatchedAuthority(t *testing.T) {
	db := new(sql.DB)
	admitted := &FixedFiatRuntimeHTTPAdmission{db: db,
		state: FixedFiatRuntimeState{Profile: FixedFiatRuntimeManual, WriterCapability: true}}
	policy := fixedFiatHTTPBridgePolicy(t)
	zeroPolicy := orderstore.ManualRUBPolicy{}
	ready := PaymentServices{Ready: func(context.Context, string) (bool, error) { return false, nil }}
	for _, tc := range []struct {
		name   string
		a      *FixedFiatRuntimeHTTPAdmission
		db     *sql.DB
		origin string
		p      PaymentServices
		rule   *orderstore.ManualRUBPolicy
	}{
		{"nil", nil, db, fixedFiatHTTPBridgeOrigin, ready, nil},
		{"zero-admission", &FixedFiatRuntimeHTTPAdmission{}, db, fixedFiatHTTPBridgeOrigin, ready, nil},
		{"invalid-profile", &FixedFiatRuntimeHTTPAdmission{db: db}, db, fixedFiatHTTPBridgeOrigin, ready, nil},
		{"different-handle", admitted, new(sql.DB), fixedFiatHTTPBridgeOrigin, ready, &policy},
		{"nil-handle", admitted, nil, fixedFiatHTTPBridgeOrigin, ready, nil},
		{"bad-origin", admitted, db, "http://pay.example.org", ready, &policy},
		{"path-origin", admitted, db, "https://pay.example.org/path", ready, nil},
		{"missing-readiness", admitted, db, fixedFiatHTTPBridgeOrigin, PaymentServices{}, &policy},
		{"zero-protected-policy", admitted, db, fixedFiatHTTPBridgeOrigin, ready, &zeroPolicy},
		{"existing-read-target", admitted, db, fixedFiatHTTPBridgeOrigin, PaymentServices{fixedFiatReadTarget: &fixedFiatHTTPReadTarget{}}, nil},
		{"already-selected", admitted, db, fixedFiatHTTPBridgeOrigin, PaymentServices{fixedFiatRead: true}, nil},
		{"inconsistent-selection", admitted, db, fixedFiatHTTPBridgeOrigin, PaymentServices{manualRUBCreate: &manualRUBHTTPSelection{}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.a.Bind(tc.db, tc.origin, tc.p, tc.rule)
			if !errors.Is(err, errFixedFiatRuntimeUnattested) || got.fixedFiatRead || got.fixedFiatReadTarget != nil || got.manualRUBCreate != nil {
				t.Fatal("unqualified HTTP composition was not empty")
			}
		})
	}
	if a, err := AdmitFixedFiatRuntimeHTTP(t.Context(), db, nil, FixedFiatRuntimePin{}); a != nil || !errors.Is(err, errFixedFiatRuntimeUnattested) {
		t.Fatal("public wrapper accepted an unpinned runtime")
	}
}

func TestFixedFiatRuntimeHTTPAdmissionCannotBeRemountedOnOtherTarget(t *testing.T) {
	db := new(sql.DB)
	a := &FixedFiatRuntimeHTTPAdmission{db: db,
		state: FixedFiatRuntimeState{Profile: FixedFiatRuntimeReadDrain}}
	selected, err := a.Bind(db, fixedFiatHTTPBridgeOrigin, PaymentServices{}, nil)
	if err != nil {
		t.Fatal("read-only selection unexpectedly refused")
	}
	cfg := HTTPConfig{CheckoutOrigin: fixedFiatHTTPBridgeOrigin,
		OwnerOrigin: "https://owner.example.org", OwnerAssets: fstest.MapFS{}}
	if handler, err := NewHTTP(new(sql.DB), cfg, selected); handler != nil || !errors.Is(err, errFixedFiatRuntimeUnattested) {
		t.Fatal("sealed read selection reached router on a different DB handle")
	}
	cfg.CheckoutOrigin = "https://other-pay.example.org"
	if handler, err := NewHTTP(db, cfg, selected); handler != nil || !errors.Is(err, errFixedFiatRuntimeUnattested) {
		t.Fatal("sealed read selection reached router at a different origin")
	}
	cfg.CheckoutOrigin = fixedFiatHTTPBridgeOrigin
	selected.fixedFiatRead = false
	if handler, err := NewHTTP(db, cfg, selected); handler != nil || !errors.Is(err, errFixedFiatRuntimeUnattested) {
		t.Fatal("inconsistent sealed read selector reached router")
	}
}

// The report reattests the immutable startup selection inside its own
// repeatable read. This injected driver checks the client boundary, not PG.
func TestFixedFiatRuntimeHTTPCommonReadRetainsInvoiceHookSelection(t *testing.T) {
	var digest [sha256.Size]byte
	if _, err := hex.Decode(digest[:], []byte(FixedFiatManualCommonCatalogSHA256)); err != nil {
		t.Fatal("published Installed core pin not parseable")
	}
	const profile = FixedFiatRuntimeManualCommon
	steps := append(EthereumDelegatedRuntimeMigrations(true, true, true, true, true, true, true),
		USDCPreviewDebtMigration(), FixedFiatOffMigration(), FixedFiatReadDrainMigration(),
		FixedFiatManualIssueMigration(), FixedFiatManualCommonMigration())
	ledger, ok := fixedFiatRuntimeLedger(profile, steps)
	if !ok {
		t.Fatal("expected compiled Installed migration prefix")
	}
	for _, tc := range []struct {
		name        string
		hook        []driver.Value
		coreHash    string
		coreQueries int
		pass        bool
	}{
		{"OFF keeps original query", nil, FixedFiatManualCommonCatalogSHA256, 1, true},
		{"ON qualified current hook", []driver.Value{int64(41002), true}, FixedFiatManualCommonCatalogSHA256, 1, true},
		{"ON hook absent", []driver.Value{int64(0), true}, FixedFiatManualCommonCatalogSHA256, 0, false},
		{"ON hook drift", []driver.Value{int64(41002), false}, FixedFiatManualCommonCatalogSHA256, 0, false},
		{"ON other catalog drift", []driver.Value{int64(41002), true}, strings.Repeat("a", 64), 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			witness := &fixedFiatRuntimeSnapshotDriver{t: t, version: profile,
				row: []driver.Value{true, false, tc.coreHash}, hook: tc.hook, ledger: ledger}
			var connector driver.Connector = witness
			if tc.hook == nil {
				connector = &fixedFiatHTTPBridgeDriver{fixedFiatRuntimeSnapshotDriver: witness, ledger: ledger}
			}
			db := sql.OpenDB(connector)
			defer db.Close()
			a := &FixedFiatRuntimeHTTPAdmission{
				db: db, state: FixedFiatRuntimeState{Profile: profile}, commonLedger: ledger,
				pin: FixedFiatRuntimePin{Profile: profile, CatalogSHA256: digest, RequireProjectInvoiceCreatedHook: tc.hook != nil},
			}
			tx, err := db.BeginTx(t.Context(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
			if err != nil {
				t.Fatal("cannot begin report snapshot")
			}
			defer tx.Rollback()
			err = a.checkCommonReadSnapshot(t.Context(), tx)
			if (tc.pass && err != nil) || (!tc.pass && !errors.Is(err, errFixedFiatRuntimeUnattested)) {
				t.Fatalf("unexpected report snapshot admission: %v", err)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal("report no longer owns the supplied snapshot")
			}
			wantHookQueries := 0
			if tc.hook != nil {
				wantHookQueries = 2
			}
			if witness.begins != 1 || witness.settings != 1 || witness.hookQueries != wantHookQueries ||
				witness.queries != tc.coreQueries || witness.rollbacks != 1 || witness.open {
				t.Fatal("report attestation changed the snapshot or used a fallback")
			}
		})
	}

	t.Run("ordinary router optional owner policy", func(t *testing.T) {
		hash, err := bcrypt.GenerateFromPassword([]byte("fixture-password"), bcrypt.DefaultCost)
		if err != nil {
			t.Fatal(err)
		}
		cfg := HTTPConfig{
			OwnerOrigin: "https://owner.example.org", CheckoutOrigin: fixedFiatHTTPBridgeOrigin,
			Username: "fixture-owner", PasswordHash: string(hash),
			OwnerAssets: fstest.MapFS{
				"owner-cookie.html":        {Data: []byte(`<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1"><script type="module" src="/owner-cookie-assets/assets/owner-12345678.js"></script>`)},
				"assets/owner-12345678.js": {Data: []byte("export {};")},
			},
		}
		for _, tc := range []struct {
			name, setting string
			qualified     bool
			wantErr       bool
			want          int
		}{
			{"default does not probe even when projection would qualify", "", true, false, http.StatusNotFound},
			{"zero does not probe", "0", true, false, http.StatusNotFound},
			{"malformed does not probe", "1\n", true, true, http.StatusNotFound},
			{"explicit qualification refuses absent projection", "1", false, true, http.StatusNotFound},
			{"explicitly admitted route requires owner session", "1", true, false, http.StatusForbidden},
		} {
			t.Run(tc.name, func(t *testing.T) {
				snapshot := &fixedFiatRuntimeSnapshotDriver{
					t: t, version: profile, row: []driver.Value{true, false, FixedFiatManualCommonCatalogSHA256},
				}
				d := &fixedFiatPolicyMountProbeDriver{
					fixedFiatHTTPBridgeDriver: &fixedFiatHTTPBridgeDriver{fixedFiatRuntimeSnapshotDriver: snapshot, ledger: ledger},
					qualified:                 tc.qualified,
				}
				db := sql.OpenDB(d)
				defer db.Close()
				a := &FixedFiatRuntimeHTTPAdmission{
					db: db, state: FixedFiatRuntimeState{Profile: profile}, commonLedger: ledger,
					pin: FixedFiatRuntimePin{Profile: profile, CatalogSHA256: digest},
				}
				p, err := a.BindCommon(db, cfg.CheckoutOrigin, PaymentServices{Ready: func(context.Context, string) (bool, error) {
					return false, nil
				}}, false)
				if err != nil {
					t.Fatal(err)
				}
				assertProbes := func(want int) {
					t.Helper()
					if d.connects != want || snapshot.begins != want || snapshot.settings != want || snapshot.queries != want ||
						snapshot.rollbacks != want || snapshot.open || d.projectionQueries != want {
						t.Fatalf("SQL on the default or router path; want %d explicit qualification probes", want)
					}
				}
				// Another admission for this very pool cannot opt in a previously bound value.
				other := *a
				if unchanged, err := other.BindCommonOwnerPolicyRead(t.Context(), p); !errors.Is(err, errFixedFiatRuntimeUnattested) || unchanged.commonManualFiat != p.commonManualFiat {
					t.Fatal("owner policy accepted another admission or changed ordinary routing")
				}
				assertProbes(0)
				wantProbes := 0
				if tc.setting == "1" {
					wantProbes = 1
				}
				ordinary := p.commonManualFiat
				p, err = a.SelectCommonOwnerPolicyRead(t.Context(), p, tc.setting)
				selected := tc.setting == "1" && tc.qualified
				if (err != nil) != tc.wantErr || ordinary.ownerPolicyRead != nil ||
					(p.commonManualFiat != ordinary) != selected || (p.commonManualFiat.ownerPolicyRead != nil) != selected ||
					p.commonManualFiat.issue != ordinary.issue {
					t.Fatal("startup selection changed ordinary or issuance bindings")
				}
				assertProbes(wantProbes)
				h, err := NewHTTP(db, cfg, p)
				if err != nil {
					t.Fatal(err)
				}
				assertProbes(wantProbes)
				project := cfg.OwnerOrigin + "/api/admin/projects/prj_" + strings.Repeat("a", 32)
				for _, check := range []struct {
					method, path string
					want         int
				}{
					{http.MethodGet, "/manual-fiat-policy/JPY", tc.want},
					{http.MethodPost, "/payments/v2", http.StatusNotFound},
				} {
					w := httptest.NewRecorder()
					h.ServeHTTP(w, httptest.NewRequest(check.method, project+check.path, nil))
					if w.Code != check.want || strings.Contains(w.Body.String(), "fiat_per_usdt") {
						t.Fatalf("%s %s got %d, want %d", check.method, check.path, w.Code, check.want)
					}
				}
				// Without a session, even CSV negotiation must not reveal a
				// project lookup or change the standard JSON auth response.
				badProject := cfg.OwnerOrigin + "/api/admin/projects/not-a-project"
				for _, reportProject := range []string{project, badProject} {
					w := httptest.NewRecorder()
					req := httptest.NewRequest(http.MethodGet, reportProject+"/report/original-currency", nil)
					req.Header.Set("Accept", "text/csv")
					h.ServeHTTP(w, req)
					if w.Code != http.StatusForbidden || w.Body.String() != `{"code":403,"error":{"code":"auth.session_expired"}}` ||
						w.Header().Get("Content-Type") != "application/json; charset=utf-8" ||
						w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Vary") != "Accept" ||
						w.Header().Get("Content-Disposition") != "" {
						t.Fatal("original-currency report did not give the same private JSON session refusal")
					}
				}
				assertProbes(wantProbes)
			})
		}
	})
}

type fixedFiatPolicyMountProbeDriver struct {
	*fixedFiatHTTPBridgeDriver
	qualified         bool
	connects          int
	projectionQueries int
}

func (d *fixedFiatPolicyMountProbeDriver) Connect(context.Context) (driver.Conn, error) {
	d.connects++
	return d, nil
}

func (d *fixedFiatPolicyMountProbeDriver) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if !strings.Contains(q, "'huetix_m0.read_manual_fiat_owner_policy_v1(text,text,text,text)'") {
		return d.fixedFiatHTTPBridgeDriver.QueryContext(ctx, q, args)
	}
	if !d.open || d.settings != 1 || d.queries != 1 || d.projectionQueries != 0 || len(args) != 1 ||
		args[0].Value != "153c8b68d7d396aff6d86e39d0c3018572fe9b1632c3eeba7f0662ec2ed0b189" ||
		!strings.Contains(q, "pg_catalog.pg_proc") || strings.Contains(q, "FROM huetix_m0.read_manual_fiat_owner_policy_v1(") {
		d.t.Fatal("owner policy preflight escaped the existing stock snapshot")
	}
	d.projectionQueries++
	return &fixedFiatRuntimeSnapshotRows{
		values: []driver.Value{d.qualified}, columns: []string{"admitted"},
	}, nil
}

func fixedFiatHTTPBridgePolicy(t *testing.T) orderstore.ManualRUBPolicy {
	t.Helper()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	p, err := orderstore.NewManualRUBPolicy(orderstore.ManualRUBPolicyConfig{
		ProjectID: "prj_" + strings.Repeat("a", 32), ActorID: "fixture-manual-actor", Revision: "fixture-rule-1",
		InstallationRevision: "fixture-installation-1", AmountRevision: "fixture-amount-1",
		FiatPerUSDT: "100.00", RecordedAt: now.Add(-2 * time.Minute), StartsAt: now.Add(-time.Minute),
		EndsAt: now.Add(3 * time.Minute), CallbackVersion: 2,
		Amounts: fiatamount.Policy{MinFiatMinor: "100", MaxFiatMinor: "1000000",
			MinFiatPerAsset: "50.00", MaxFiatPerAsset: "200.00", MaxAdjustmentCents: 4},
	})
	if err != nil {
		t.Fatal("known test policy rejected")
	}
	return p
}
