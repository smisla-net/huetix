package orderstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
)

func testManualRUBPolicyConfig() ManualRUBPolicyConfig {
	start := time.Date(2026, 12, 9, 12, 0, 0, 123456000, time.UTC)
	return ManualRUBPolicyConfig{
		ProjectID: "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ActorID:   "operator-a", Revision: "rub-a-42", InstallationRevision: "configuration-7",
		AmountRevision: "amounts-a-3", FiatPerUSDT: "125.50",
		RecordedAt: start.Add(-time.Minute), StartsAt: start, EndsAt: start.Add(time.Hour), CallbackVersion: 17,
		Amounts: fiatamount.Policy{
			MinFiatMinor: "100", MaxFiatMinor: "1000000", MinFiatPerAsset: "100", MaxFiatPerAsset: "150",
			MaxAdjustmentCents: 4,
		},
	}
}

func TestManualRUBPolicyRejection(t *testing.T) {
	for name, edit := range map[string]func(*ManualRUBPolicyConfig){
		"foreign-id-syntax":                 func(c *ManualRUBPolicyConfig) { c.ProjectID = "prj_" + strings.Repeat("A", 32) },
		"missing-hook-v2":                   func(c *ManualRUBPolicyConfig) { c.CallbackVersion = 0 },
		"unknown-actor":                     func(c *ManualRUBPolicyConfig) { c.ActorID = "" },
		"injected-actor":                    func(c *ManualRUBPolicyConfig) { c.ActorID = "operator\na" },
		"missing-revision":                  func(c *ManualRUBPolicyConfig) { c.Revision = "" },
		"missing-installation-revision":     func(c *ManualRUBPolicyConfig) { c.InstallationRevision = "" },
		"missing-amount-revision":           func(c *ManualRUBPolicyConfig) { c.AmountRevision = "" },
		"invalid-order":                     func(c *ManualRUBPolicyConfig) { c.RecordedAt = c.StartsAt.Add(time.Microsecond) },
		"invalid-precision":                 func(c *ManualRUBPolicyConfig) { c.StartsAt = c.StartsAt.Add(time.Nanosecond) },
		"empty-time-window":                 func(c *ManualRUBPolicyConfig) { c.EndsAt = c.StartsAt },
		"saturated-time-window":             func(c *ManualRUBPolicyConfig) { c.EndsAt = c.StartsAt.AddDate(400, 0, 0) },
		"zero-rate":                         func(c *ManualRUBPolicyConfig) { c.FiatPerUSDT = "0.00" },
		"exponent-rate":                     func(c *ManualRUBPolicyConfig) { c.FiatPerUSDT = "1.255e2" },
		"rate-outside":                      func(c *ManualRUBPolicyConfig) { c.FiatPerUSDT = "150.01" },
		"noncanonical-minor":                func(c *ManualRUBPolicyConfig) { c.Amounts.MinFiatMinor = "0100" },
		"settings-do-not-guarantee-quantum": func(c *ManualRUBPolicyConfig) { c.Amounts.MinFiatMinor = "1" },
		"reversed-range":                    func(c *ManualRUBPolicyConfig) { c.Amounts.MaxFiatMinor = "99" },
		"above-rub-storage-cap":             func(c *ManualRUBPolicyConfig) { c.Amounts.MaxAdjustmentCents = 5 },
		"too-many-steps":                    func(c *ManualRUBPolicyConfig) { c.Amounts.MaxAdjustmentCents = 101 },
	} {
		t.Run(name, func(t *testing.T) {
			c := testManualRUBPolicyConfig()
			edit(&c)
			got, err := NewManualRUBPolicy(c)
			if !errors.Is(err, ErrInvalid) || got != (ManualRUBPolicy{}) {
				t.Fatal("invalid protected policy was not refused")
			}
		})
	}
}

func TestManualRUBAllocationExactSavedCheckout(t *testing.T) {
	cfg := testManualRUBPolicyConfig()
	p, err := NewManualRUBPolicy(cfg)
	if err != nil {
		t.Fatal(err)
	}
	in, err := ParseManualRUBIntent("ord-42", fiatamount.BSCUSDTMethod, "RUB", "1000.5")
	if err != nil {
		t.Fatal(err)
	}
	when, project := cfg.StartsAt.Add(7*time.Second+2*time.Microsecond), cfg.ProjectID
	// Subsequent edits to the configuration copy cannot change this instance.
	cfg.FiatPerUSDT, cfg.Revision, cfg.CallbackVersion = "142", "replacement", 18
	calls := 0
	plan, err := planManualRUBAllocation(p, project, in, when, func(created time.Time, base string) (int64, error) {
		calls++
		if !created.Equal(when.Truncate(time.Second)) || base != "7.97" {
			t.Fatal("unqualified allocation inputs")
		}
		return 4, nil
	})
	if err != nil || calls != 1 || plan.callbackVersion != 17 || plan.originalID != "ord-42" ||
		!plan.created.Equal(when.Truncate(time.Second)) || !plan.expires.Equal(plan.created.Add(20*time.Minute)) {
		t.Fatal("unexpected immutable allocation scope")
	}
	terms, err := fiatorder.ReadSavedJSONV1(plan.savedJSON)
	if err != nil || terms.DTO() != plan.terms.DTO() {
		t.Fatal("saved quote cannot be reopened")
	}
	stored := terms.DTO()
	if stored.Original.Currency != fiatamount.RUB || stored.Original.Decimal != "1000.50" || stored.Original.Minor != "100050" ||
		stored.Evidence.FiatPerAsset != "125.50" || stored.Evidence.ManualActor != "operator-a" ||
		stored.Evidence.GlobalRevision != "configuration-7" || stored.Evidence.ProjectRevision != "rub-a-42" ||
		stored.Allocation.PolicyRevision != "amounts-a-3" || stored.Allocation.BaseAsset != "7.97" ||
		stored.Allocation.Adjustment != "0.04" || stored.Allocation.PayableRaw != "8010000000000000000" ||
		stored.Pair.TokenContract != TokenContract || stored.Pair.ChainID != ChainID || stored.Pair.Decimals != 18 ||
		!stored.IssuedAt.Equal(when) || !stored.SourceFreshUntil.Equal(cfg.EndsAt) {
		t.Fatal("saved quote was changed")
	}
	// The buyer projection must reuse the saved quote.
	view, err := fiatorder.ProjectCheckoutV2(fiatorder.CheckoutRowV2{
		TradeID: "MANUALRUBABCDEFGHI", Method: "usdt.bep20", Recipient: "0x" + strings.Repeat("1", 40),
		PayableRaw: stored.Allocation.PayableRaw, Status: "waiting", CreatedAt: plan.created, ExpiresAt: plan.expires,
	}, terms)
	if err != nil || view.Schema != fiatorder.CheckoutSchemaV2 || view.Fiat != fiatamount.RUB ||
		view.Money != "1000.50" || view.ActualAmount != "8.01" || view.RateUnit != "RUB/USDT" {
		t.Fatalf("exact stock typed checkout projection not available: %v", err)
	}
}

func TestManualRUBAllocationClosedBeforeSlotRead(t *testing.T) {
	cfg := testManualRUBPolicyConfig()
	p, err := NewManualRUBPolicy(cfg)
	if err != nil {
		t.Fatal(err)
	}
	parse := func(value string) ManualRUBIntent {
		in, err := ParseManualRUBIntent("ord", "usdt.bep20", "RUB", value)
		if err != nil {
			t.Fatal(err)
		}
		return in
	}
	in := parse("1.00")
	for _, tc := range []struct {
		name, project string
		policy        ManualRUBPolicy
		now           time.Time
		intent        ManualRUBIntent
		expected      error
	}{
		{"off", cfg.ProjectID, ManualRUBPolicy{}, cfg.StartsAt, in, ErrPaymentNotReady},
		{"foreign", "prj_" + strings.Repeat("b", 32), p, cfg.StartsAt, in, ErrPaymentNotReady},
		{"too early", cfg.ProjectID, p, cfg.StartsAt.Add(-time.Microsecond), in, ErrPaymentNotReady},
		{"at expiry", cfg.ProjectID, p, cfg.EndsAt, in, ErrPaymentNotReady},
		{"below min", cfg.ProjectID, p, cfg.StartsAt, parse("0.99"), ErrInvalid},
		{"above max", cfg.ProjectID, p, cfg.StartsAt, parse("10000.01"), ErrInvalid},
		{"empty intent", cfg.ProjectID, p, cfg.StartsAt, ManualRUBIntent{}, ErrInvalid},
		{"clock precision", cfg.ProjectID, p, cfg.StartsAt.Add(time.Nanosecond), in, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := planManualRUBAllocation(tc.policy, tc.project, tc.intent, tc.now, func(time.Time, string) (int64, error) {
				t.Fatal("unqualified intent reached stock allocation")
				return 0, nil
			})
			if !errors.Is(err, tc.expected) || out != (manualRUBAllocation{}) {
				t.Fatal("invalid invoice escaped planner")
			}
		})
	}
	for _, two := range [][2]string{{"usdt.bep20", "USD"}, {"USDT.BEP20", "RUB"}, {"usdc.bep20", "RUB"}, {"usdt.ton", "RUB"}, {"usdt.bep20", "rub"}} {
		if _, err := ParseManualRUBIntent("ord", two[0], two[1], "1"); !errors.Is(err, ErrInvalid) {
			t.Fatal("unsupported currency or rail accepted")
		}
	}
	for _, amount := range []string{"0", "1e3", "01.20", "1.234", "12,30", " 1.00", "+1"} {
		if _, err := ParseManualRUBIntent("ord", "usdt.bep20", "RUB", amount); !errors.Is(err, ErrInvalid) {
			t.Fatal("nonexact amount accepted")
		}
	}
}

func TestManualRUBAllocationDoesNotInventAnotherSlot(t *testing.T) {
	cfg := testManualRUBPolicyConfig()
	p, err := NewManualRUBPolicy(cfg)
	if err != nil {
		t.Fatal(err)
	}
	in, err := ParseManualRUBIntent("order", "usdt.bep20", "RUB", "1000")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		step        int64
		issue, want error
	}{
		{0, ErrAmountCapacity, ErrAmountCapacity},
		{0, ErrUnavailable, ErrUnavailable},
		{-1, nil, ErrUnavailable},
		{5, nil, ErrAmountCapacity},
	} {
		count := 0
		got, err := planManualRUBAllocation(p, cfg.ProjectID, in, cfg.StartsAt, func(time.Time, string) (int64, error) {
			count++
			return tc.step, tc.issue
		})
		if count != 1 || got != (manualRUBAllocation{}) || !errors.Is(err, tc.want) {
			t.Fatal("planner retried, forged or silently raised a reserved amount")
		}
	}
	cfg.Amounts.MaxAdjustmentCents = 0
	zero, err := NewManualRUBPolicy(cfg)
	if err != nil {
		t.Fatal(err)
	}
	got, err := planManualRUBAllocation(zero, cfg.ProjectID, in, cfg.EndsAt.Add(-time.Microsecond), func(time.Time, string) (int64, error) { return 0, nil })
	if err != nil || got.terms.DTO().Allocation.Adjustment != "0.00" {
		t.Fatal("explicit no-uplift policy refused the exact available base")
	}
	got, err = prepareManualRUBAllocation(context.Background(), nil, p, cfg.ProjectID, "", in)
	if !errors.Is(err, ErrUnavailable) || got != (manualRUBAllocation{}) {
		t.Fatal("nil transaction prepared terms")
	}
}

func TestManualRUBIssuerKeepsScopeOffAndPrivate(t *testing.T) {
	cfg := testManualRUBPolicyConfig()
	p, err := NewManualRUBPolicy(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s := &Store{DB: &sql.DB{}, CheckoutOrigin: "https://pay.example"}
	// OFF, absent readiness and foreign Store never run admission SQL.
	if got, err := NewManualRUBIssuer(ctx, s, p); got != nil || !errors.Is(err, ErrUnavailable) {
		t.Fatal("absent required normal readiness did not preclude selection")
	}
	i := &ManualRUBIssuer{store: s, origin: s.CheckoutOrigin, db: s.DB, policy: p}
	foreign := &Store{DB: s.DB, CheckoutOrigin: s.CheckoutOrigin}
	if !i.ForStore(s) || i.ForStore(foreign) || (*ManualRUBIssuer)(nil).ForStore(s) {
		t.Fatal("issuer not pinned to the admitted stock store")
	}
	changed := *s
	s.DB = &sql.DB{}
	if i.ForStore(s) {
		t.Fatal("issuer accepted a replaced DB handle")
	}
	*s = changed
	s.CheckoutOrigin = "https://another.example"
	if i.ForStore(s) {
		t.Fatal("issuer accepted a changed checkout origin")
	}
	raw, err := json.Marshal(FixedFiatSavedRead{ProjectID: cfg.ProjectID})
	if err != nil || strings.Contains(string(raw), cfg.ProjectID) {
		t.Fatal("internal project proof leaked into projection")
	}
	if _, _, err := i.Issue(ctx, cfg.ProjectID, ManualRUBIntent{}, nil); !errors.Is(err, ErrUnavailable) {
		t.Fatal("issuer accepted missing authorization")
	}
}

func TestManualRUBIssuerGuardsCanonicalDestination(t *testing.T) {
	ok := sql.NullString{Valid: true, String: "0x" + strings.Repeat("a", 40)}
	if !usableManualRUBRecipient(ok) {
		t.Fatal("canonical destination refused")
	}
	for _, bad := range []sql.NullString{
		{String: ok.String}, {Valid: true, String: "0x" + strings.Repeat("0", 40)},
		{Valid: true, String: "0x" + strings.Repeat("A", 40)}, {Valid: true, String: TokenContract},
		{Valid: true, String: "0x1234"},
	} {
		if usableManualRUBRecipient(bad) {
			t.Fatal("invalid recipient reached readiness")
		}
	}
	const suffixLen = len("/pay/checkout/") + 18
	if !manualRUBCheckoutOriginFits(strings.Repeat("a", 512-suffixLen)) ||
		manualRUBCheckoutOriginFits(strings.Repeat("a", 513-suffixLen)) {
		t.Fatal("saved checkout URL bound inconsistent")
	}
}

// This is a fault-injected database/sql client test. The isolated joined
// PostgreSQL case still must prove the real function and durable rollback.
func TestManualRUBIssuerRollsBackWrongPersistedStartHeight(t *testing.T) {
	for _, tc := range []struct {
		name   string
		height driver.Value
		ok     bool
	}{
		{"exact", int64(712), true},
		{"earlier-positive", int64(711), false},
		{"later-positive", int64(713), false},
		{"missing", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testManualRUBPolicyConfig()
			p, err := NewManualRUBPolicy(cfg)
			if err != nil {
				t.Fatal(err)
			}
			in, err := ParseManualRUBIntent("order-rub", "usdt.bep20", "RUB", "1000.50")
			if err != nil {
				t.Fatal(err)
			}
			f := &manualRUBHeightDriver{t: t, cfg: cfg, persisted: tc.height, recipient: "0x" + strings.Repeat("1", 40)}
			db := sql.OpenDB(f)
			defer db.Close()
			issuer := &ManualRUBIssuer{db: db, policy: p, origin: "https://pay.example",
				ready: func(_ context.Context, got string) (bool, error) {
					if f.inTx || got != f.recipient {
						t.Fatal("readiness not outside locked transaction")
					}
					return true, nil
				}}
			calls := 0
			out, created, err := issuer.Issue(context.Background(), cfg.ProjectID, in,
				func(_ context.Context, tx *sql.Tx, project string) error {
					if tx == nil || !f.inTx || project != cfg.ProjectID {
						t.Fatal("wrong transaction authorization scope")
					}
					calls++
					return nil
				})
			if calls != 2 || f.capability != 1 || f.postcondition != 1 {
				t.Fatal("did not reach exact postcondition after one scoped candidate write")
			}
			if tc.ok {
				if err != nil || !created || !f.committed || f.stagedRollback ||
					out.ProjectID != cfg.ProjectID || out.Checkout.TradeID != f.trade || out.Checkout.Money != "1000.50" {
					t.Fatalf("exact lock height was not committed: %v", err)
				}
			} else if !errors.Is(err, ErrUnavailable) || created || out != (FixedFiatSavedRead{}) ||
				f.committed || !f.stagedRollback || f.inTx {
				t.Fatal("typed row with wrong or absent scan boundary escaped rollback")
			}
		})
	}
}

type manualRUBHeightDriver struct {
	t                                       *testing.T
	cfg                                     ManualRUBPolicyConfig
	persisted                               driver.Value
	recipient, trade, external, saved       string
	d                                       fiatorder.FixedTermsV1
	inTx, staged, stagedRollback, committed bool
	capability, postcondition               int
}

func (f *manualRUBHeightDriver) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *manualRUBHeightDriver) Driver() driver.Driver                        { return f }
func (f *manualRUBHeightDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("unexpected open")
}
func (f *manualRUBHeightDriver) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected prepare")
}
func (f *manualRUBHeightDriver) Close() error { return nil }
func (f *manualRUBHeightDriver) Begin() (driver.Tx, error) {
	return nil, errors.New("unexpected weak transaction")
}
func (f *manualRUBHeightDriver) BeginTx(_ context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if f.inTx || opts.Isolation != driver.IsolationLevel(sql.LevelReadCommitted) || opts.ReadOnly {
		f.t.Fatal("unexpected transaction mode")
	}
	f.inTx = true
	return f, nil
}
func (f *manualRUBHeightDriver) Rollback() error {
	f.stagedRollback = f.stagedRollback || f.staged
	f.inTx, f.staged = false, false
	return nil
}
func (f *manualRUBHeightDriver) Commit() error {
	if !f.inTx || !f.staged {
		f.t.Fatal("committed without staged invoice")
	}
	f.inTx, f.staged, f.committed = false, false, true
	return nil
}
func (f *manualRUBHeightDriver) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	if !f.inTx || !strings.Contains(q, "DELETE FROM huetix_m0.amount_reservations") {
		f.t.Fatal("unexpected write")
	}
	return driver.RowsAffected(0), nil
}

func (f *manualRUBHeightDriver) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if !f.inTx {
		f.t.Fatal("query outside locked transaction")
	}
	switch {
	case strings.Contains(q, "SELECT current_address, callback_version FROM huetix_m0.projects"):
		return manualRUBDriverRow(f.recipient, int64(3)), nil
	case strings.Contains(q, "SELECT start_height FROM huetix_m0.recipients"):
		return manualRUBDriverRow(int64(712)), nil
	case q == "SELECT pg_catalog.clock_timestamp()":
		return manualRUBDriverRow(f.cfg.StartsAt), nil
	case q == findAdjustment:
		return manualRUBDriverRow(int64(0)), nil
	case q == manualRUBReplayIdentity:
		if !f.staged {
			return &manualRUBDriverRows{n: 3}, nil
		}
		return manualRUBDriverRow(f.trade, "usdt.bep20", true), nil
	case q == manualRUBIssueSQL:
		f.capability++
		if f.staged || len(args) != 7 || args[0].Value != f.cfg.ProjectID || args[3].Value != f.recipient ||
			args[4].Value != int64(712) || args[5].Value != f.cfg.CallbackVersion {
			f.t.Fatal("capability did not receive locked height")
		}
		f.external, f.trade, f.saved = args[1].Value.(string), args[2].Value.(string), args[6].Value.(string)
		terms, err := fiatorder.ReadSavedJSONV1(f.saved)
		if err != nil {
			return nil, err
		}
		f.d, f.staged = terms.DTO(), true
		return manualRUBDriverRow(true), nil
	case strings.HasPrefix(q, fixedFiatSavedReadSQL):
		if !f.staged {
			f.t.Fatal("read unissued invoice")
		}
		v := f.d.Allocation
		created := f.d.IssuedAt.Truncate(time.Second)
		return manualRUBDriverRow(f.trade, f.cfg.ProjectID, f.external, "usdt.bep20", f.recipient,
			v.PayableRaw, "https://pay.example/pay/checkout/"+f.trade, created, created.Add(invoiceTTL),
			"waiting", true, FixedFiatCallbackProfileV2, fixedFiatBSCOrderPolicy, f.saved, v.BaseAsset, v.Adjustment,
			f.d.Evidence.SourceRevision, f.d.Evidence.EffectiveAt), nil
	case strings.HasPrefix(q, "SELECT o.fixed_fiat_terms_v1::text,o.fixed_fiat_callback_version,o.start_height,"):
		f.postcondition++
		if !f.staged || len(args) != 3 || args[0].Value != f.cfg.ProjectID || args[1].Value != f.external || args[2].Value != f.trade {
			f.t.Fatal("postcondition did not address the same staged order")
		}
		return manualRUBDriverRow(f.saved, f.cfg.CallbackVersion, f.persisted, true), nil
	}
	f.t.Fatal("unexpected issuer query")
	return nil, errors.New("unexpected issuer query")
}

type manualRUBDriverRows struct {
	n    int
	vals []driver.Value
}

func manualRUBDriverRow(v ...driver.Value) *manualRUBDriverRows {
	return &manualRUBDriverRows{n: len(v), vals: v}
}
func (r *manualRUBDriverRows) Columns() []string { return make([]string, r.n) }
func (r *manualRUBDriverRows) Close() error      { return nil }
func (r *manualRUBDriverRows) Next(d []driver.Value) error {
	if r.vals == nil {
		return io.EOF
	}
	copy(d, r.vals)
	r.vals = nil
	return nil
}
