package checkoutgeo

import (
	"context"
	"crypto/ed25519"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fixture struct {
	v       *Verifier
	private ed25519.PrivateKey
	policy  Policy
	ready   FirstReady
	claim   Claim
	now     time.Time
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	var seed [32]byte
	seed[0] = 7
	private := ed25519.NewKeyFromSeed(seed[:])
	var source TrustedSource
	source.Installation[0] = 8
	copy(source.PublicKey[:], private.Public().(ed25519.PublicKey))
	source.SourceRevision, source.CatalogueRevision = 12, 25
	source.Countries = []CountryCode{"DE", "GB", "US"}
	v, err := NewVerifier(source)
	if err != nil {
		t.Fatal(err)
	}
	// The verifier's whitelist must not change with the caller's slice.
	source.Countries[0] = "ZZ"
	scope := Scope{source.Installation, "prj_" + strings.Repeat("a", 32), "T" + strings.Repeat("1", 17)}
	now := time.Date(2026, time.December, 7, 12, 0, 10, 0, time.UTC)
	binding := [32]byte{9}
	f := fixture{
		v: v, private: private, now: now,
		policy: Policy{scope, PolicySwitch{true, 1}, PolicySwitch{true, 2}, ConsentProof{PolicySwitch{true, 3}, binding}},
		ready:  FirstReady{scope, binding, now.Add(-time.Second)},
		claim: Claim{
			Scope: scope, ExchangeBinding: binding, Country: "DE", IssuedUnixSecond: uint64(now.Add(-2 * time.Second).Unix()),
			Policy: Revisions{1, 2, 3}, SourceRevision: 12, CatalogueRevision: 25,
		},
	}
	f.sign()
	return f
}

func (f *fixture) sign() {
	copy(f.claim.Signature[:], ed25519.Sign(f.private, signingBytes(f.claim)))
}

func TestCheckoutGeoTakesOnlyExactTrustedFirstReady(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		edit func(*fixture)
		want Outcome
	}{
		{"installation_off", func(f *fixture) { f.policy.Installation.Enabled = false }, Off},
		{"project_off", func(f *fixture) { f.policy.Project.Enabled = false }, Off},
		{"consent_off", func(f *fixture) { f.policy.Consent.Enabled = false }, Off},
		{"cross_project_signed", func(f *fixture) { f.claim.Scope.ProjectID = "prj_" + strings.Repeat("b", 32); f.sign() }, NoObservation},
		{"cross_trade_signed", func(f *fixture) { f.claim.Scope.TradeID = "T" + strings.Repeat("2", 17); f.sign() }, NoObservation},
		{"wrong_exchange_signed", func(f *fixture) { f.claim.ExchangeBinding[0]++; f.sign() }, NoObservation},
		{"consent_epoch_changed", func(f *fixture) { f.policy.Consent.Revision++ }, NoObservation},
		{"consent_for_another_exchange", func(f *fixture) { f.policy.Consent.ExchangeBinding[0]++ }, NoObservation},
		{"catalogue_epoch_changed", func(f *fixture) { f.claim.CatalogueRevision++; f.sign() }, NoObservation},
		{"unknown_catalogue_code", func(f *fixture) { f.claim.Country = "ZZ"; f.sign() }, NoObservation},
		{"unsigned_derived_country", func(f *fixture) { f.claim.Country = "GB" }, NoObservation},
		{"unsigned_unknown", func(f *fixture) { f.claim.Country = UnknownCountry }, NoObservation},
		{"stale", func(f *fixture) { f.now = f.now.Add(time.Minute) }, NoObservation},
		{"not_a_saved_ready_fact", func(f *fixture) { f.ready.ObservedAt = time.Time{} }, NoObservation},
		{"unknown_signer", func(f *fixture) { f.private = ed25519.NewKeyFromSeed(make([]byte, 32)); f.sign() }, NoObservation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := f
			tc.edit(&c)
			got, err := c.v.Record(ctx, c.policy, c.ready, c.claim, c.now, func(context.Context, Observation) (bool, error) {
				t.Fatal("untrusted or OFF candidate reached a write")
				return false, nil
			})
			if got != tc.want || err != nil {
				t.Fatalf("authorization state: %q %v", got, err)
			}
		})
	}

	// This fake tests the adapter contract only; durable SQL/CAS is not
	// claimed. It cannot read arbitrary request context values.
	type requestKey struct{}
	rows := make(map[Scope]Observation)
	fakes := func(ctx context.Context, r Observation) (bool, error) {
		t.Helper()
		if d, ok := ctx.Deadline(); !ok || time.Until(d) > writeBudget || ctx.Value(requestKey{}) != nil {
			t.Fatal("analytics context is not bounded/cross-request safe")
		}
		if _, exists := rows[r.Scope()]; exists {
			return false, nil
		}
		rows[r.Scope()] = r
		return true, nil
	}
	call := func(f fixture, want Outcome) {
		t.Helper()
		got, err := f.v.Record(context.WithValue(ctx, requestKey{}, "request-only"), f.policy, f.ready, f.claim, f.now, fakes)
		if err != nil || got != want {
			t.Fatalf("first observation: got %q err %v", got, err)
		}
	}
	call(f, RecordedKnownCountry)
	old := rows[f.policy.Scope]
	if old.Country() != "DE" || !old.ObservedAt().Equal(f.ready.ObservedAt) ||
		old.Policy() != f.claim.Policy || old.SourceRevision() != 12 || old.CatalogueRevision() != 25 {
		t.Fatal("lost original coarse provenance")
	}
	repeat := f
	repeat.now = f.now.Add(3 * time.Second)
	repeat.claim.Country = "US"
	repeat.sign()
	call(repeat, NoObservation)
	if rows[f.policy.Scope] != old {
		t.Fatal("duplicate moved or replaced the first fact")
	}
	unknown := f
	unknown.policy.Scope.TradeID = "T" + strings.Repeat("3", 17)
	unknown.ready.Scope, unknown.claim.Scope = unknown.policy.Scope, unknown.policy.Scope
	unknown.claim.Country = UnknownCountry
	unknown.sign()
	call(unknown, RecordedUnknown)
	if rows[unknown.policy.Scope].Country() != UnknownCountry || len(rows) != 2 {
		t.Fatal("measured unknown is not an OFF/missing fact")
	}
	attempts := 0
	got, err := f.v.Record(ctx, f.policy, f.ready, f.claim, f.now, func(context.Context, Observation) (bool, error) {
		attempts++
		return false, errors.New("private database or unknown outcome")
	})
	if got != NoObservation || !errors.Is(err, ErrWrite) || attempts != 1 {
		t.Fatal("unknown result exposed internal diagnostics or retried")
	}
}

func TestCheckoutGeoClosedPublicationDoesNotExposeThinRemainders(t *testing.T) {
	f := newFixture(t)
	week := time.Date(2026, time.November, 9, 0, 0, 0, 0, time.UTC)
	base := ClosedCohort{
		Key:        CohortKey{f.policy.Scope.Installation, f.policy.Scope.ProjectID, week, "USDT"},
		SnapshotAt: week.Add(weekLength + bookingGrace), EvidenceCutoff: week.Add(weekLength + bookingGrace),
		CoverageComplete: true, CoverageRevision: 4, EvidenceRevision: 6, SourceRevision: 12, CatalogueRevision: 25,
		FinancialCohort: Counts{70, 35},
		Observed:        []CountryCell{{UnknownCountry, Counts{20, 10}}, {"DE", Counts{26, 14}}},
	}
	ctx := context.Background()
	write := func(context.Context, Publication) (bool, error) { return true, nil }
	for _, tc := range []struct {
		name string
		edit func(*ClosedCohort)
		want PublicationState
	}{
		{"before_deterministic_cutoff", func(c *ClosedCohort) { c.SnapshotAt = c.SnapshotAt.Add(-time.Nanosecond) }, ""},
		{"expired_source_retention", func(c *ClosedCohort) { c.SnapshotAt = week.Add(sourceRetention) }, ""},
		{"partial_unverified_coverage", func(c *ClosedCohort) { c.CoverageComplete = false }, NotPublished},
		{"one_thin_bucket", func(c *ClosedCohort) { c.Observed[0].Booked-- }, NotPublished},
		{"thin_unobserved_complement", func(c *ClosedCohort) { c.FinancialCohort = Counts{47, 24} }, NotPublished},
		{"no_observed_cells_with_bookings", func(c *ClosedCohort) { c.Observed = nil }, NotPublished},
		{"covered_empty_week", func(c *ClosedCohort) { c.FinancialCohort = Counts{}; c.Observed = nil }, Published},
		{"all_cells_safe_including_unknown", func(*ClosedCohort) {}, Published},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := base
			row.Observed = append([]CountryCell(nil), base.Observed...)
			tc.edit(&row)
			got, stored, err := f.v.Freeze(ctx, row, write)
			if err != nil || stored != (tc.want != "") || got.State != tc.want ||
				(got.Cells == nil) == (tc.want == Published) {
				t.Fatalf("unexpected closed state: %q stored=%t err=%v", got.State, stored, err)
			}
		})
	}
	for _, bad := range []func(*ClosedCohort){
		func(c *ClosedCohort) { c.Key.Asset = "TRC20" },
		func(c *ClosedCohort) { c.Key.Installation[0]++ },
		func(c *ClosedCohort) { c.EvidenceCutoff = c.EvidenceCutoff.Add(time.Hour) },
		func(c *ClosedCohort) { c.Observed[0].Country = c.Observed[1].Country },
		func(c *ClosedCohort) { c.FinancialCohort = Counts{47, 26} }, // more booked than eligible in the complement
	} {
		row := base
		row.Observed = append([]CountryCell(nil), base.Observed...)
		bad(&row)
		if got, stored, err := f.v.Freeze(ctx, row, write); got.State != "" || stored || !errors.Is(err, ErrCohort) {
			t.Fatal("invalid financial or scoped evidence released")
		}
	}

	frozen := make(map[CohortKey]Publication)
	writeOnce := func(_ context.Context, p Publication) (bool, error) {
		if _, exists := frozen[p.Key]; exists {
			return false, nil
		}
		frozen[p.Key] = p
		return true, nil
	}
	once, ok, err := f.v.Freeze(ctx, base, writeOnce)
	if err != nil || !ok || !reflect.DeepEqual(once.Cells, []CountryCell{{"DE", Counts{26, 14}}, {UnknownCountry, Counts{20, 10}}}) {
		t.Fatal("first stable publication was not sorted/exact")
	}
	once.Cells[0].Booked = 555 // the result cannot mutate the frozen candidate.
	base.Observed[1].Booked++
	if next, found, err := f.v.Freeze(ctx, base, writeOnce); err != nil || found || next.Cells != nil ||
		frozen[base.Key].Cells[0].Booked != 14 {
		t.Fatal("reevaluation replaced the prior publication or exposed a diff")
	}
}
