package checkoutgeo

import (
	"context"
	"errors"
	"sort"
	"time"
)

const (
	MinimumPerOutcome = int64(10)
	weekLength        = 7 * 24 * time.Hour
	bookingGrace      = 7 * 24 * time.Hour
	sourceRetention   = 35 * 24 * time.Hour
)

var (
	ErrCohort      = errors.New("checkout geography evidence refused")
	ErrPublication = errors.New("checkout geography publication unavailable")
)

type PublicationState string

const (
	NotPublished PublicationState = "not_published"
	Published    PublicationState = "published"
)

type CohortKey struct {
	Installation [16]byte
	ProjectID    string
	WeekUTC      time.Time // Monday, exactly midnight UTC
	Asset        string    // canonical settlement asset, not a caller-chosen label
}

type Counts struct {
	Eligible int64
	Booked   int64
}

type CountryCell struct {
	Country CountryCode
	Counts
}

// ClosedCohort is produced by a trusted scheduled reducer, not query params.
// Both totals and cells use the same first sealed read snapshot, exact
// asset/issued week, and only bookings with canonical evidence included
// before the fixed cutoff. The stock ledger has no generic booking time;
// never infer "recorded by cutoff" from inclusion. Coverage
// proves full operation across the measurement window and retained inputs;
// existence of a cell or lack of a match must never imply coverage.
type ClosedCohort struct {
	Key               CohortKey
	SnapshotAt        time.Time
	EvidenceCutoff    time.Time
	CoverageComplete  bool
	CoverageRevision  uint64
	EvidenceRevision  uint64
	SourceRevision    uint64
	CatalogueRevision uint64
	FinancialCohort   Counts
	Observed          []CountryCell
}

// Publication stores cells only when ALL nonempty cells and the unobserved
// complement meet the privacy floor. No country label, counts, suppressed
// cell cardinality or complement is returned for a withheld asset/week.
type Publication struct {
	Key               CohortKey
	Cutoff            time.Time
	SnapshotAt        time.Time
	State             PublicationState
	Cells             []CountryCell
	CoverageRevision  uint64
	EvidenceRevision  uint64
	SourceRevision    uint64
	CatalogueRevision uint64
}

// FreezeOnce must provision exactly one row (including a withheld decision)
// per CohortKey and return true only on independently committed insert. It
// never replaces a prior row or derives a new version key. Readers must read
// that scoped immutable snapshot, NOT call Freeze on each HTTP request.
type FreezeOnce func(context.Context, Publication) (bool, error)

// Freeze returns a publication only if the first closed result committed.
// It should be invoked by the bounded trusted scheduler, not an interactive
// report nor a tool probing how suppression changes with inputs.
func (v *Verifier) Freeze(ctx context.Context, in ClosedCohort, write FreezeOnce) (Publication, bool, error) {
	var zero Publication
	if ctx.Err() != nil || write == nil {
		return zero, false, nil
	}
	pub, closed, err := v.closedPublication(in)
	if err != nil || !closed {
		return zero, false, err
	}
	ctx, cancel := context.WithTimeout(ctx, writeBudget)
	defer cancel()
	if ctx.Err() != nil {
		return zero, false, nil
	}
	ok, err := write(noRequestContext{ctx}, clonePublication(pub))
	if err != nil {
		return zero, false, ErrPublication
	}
	if !ok {
		return zero, false, nil
	}
	return pub, true, nil
}

func (v *Verifier) closedPublication(in ClosedCohort) (Publication, bool, error) {
	var zero Publication
	k := in.Key
	if v == nil || len(v.countries) == 0 || k.Installation != v.installation || !validProjectID(k.ProjectID) ||
		!validAsset(k.Asset) || !validTime(k.WeekUTC) || !validTime(in.SnapshotAt) ||
		k.WeekUTC.Location() != time.UTC || k.WeekUTC.Weekday() != time.Monday ||
		k.WeekUTC.Hour() != 0 || k.WeekUTC.Minute() != 0 || k.WeekUTC.Second() != 0 || k.WeekUTC.Nanosecond() != 0 ||
		!validRevision(in.EvidenceRevision) || in.SourceRevision != v.sourceRevision ||
		in.CatalogueRevision != v.catalogueRevision {
		return zero, false, ErrCohort
	}
	cutoff := k.WeekUTC.Add(weekLength + bookingGrace)
	if !in.EvidenceCutoff.Equal(cutoff) {
		return zero, false, ErrCohort
	}
	if in.SnapshotAt.Before(cutoff) || !in.SnapshotAt.Before(k.WeekUTC.Add(sourceRetention)) {
		return zero, false, nil
	}
	pub := Publication{
		Key: k, Cutoff: cutoff, SnapshotAt: in.SnapshotAt.UTC(), State: NotPublished, CoverageRevision: in.CoverageRevision,
		EvidenceRevision: in.EvidenceRevision, SourceRevision: v.sourceRevision, CatalogueRevision: v.catalogueRevision,
	}
	if !in.CoverageComplete {
		// Unknown coverage does not emit an empty measured result.
		return pub, true, nil
	}
	if !validRevision(in.CoverageRevision) || !validCounts(in.FinancialCohort) || len(in.Observed) > len(v.countries)+1 {
		return zero, false, ErrCohort
	}
	remaining := in.FinancialCohort
	seen := make(map[CountryCode]bool, len(in.Observed))
	thin := false
	for _, cell := range in.Observed {
		_, known := v.countries[cell.Country]
		if (!known && cell.Country != UnknownCountry) || seen[cell.Country] || cell.Eligible == 0 ||
			!validCounts(cell.Counts) || cell.Eligible > remaining.Eligible || cell.Booked > remaining.Booked {
			return zero, false, ErrCohort
		}
		seen[cell.Country] = true
		remaining.Eligible -= cell.Eligible
		remaining.Booked -= cell.Booked
		thin = thin || !aboveFloor(cell.Counts)
	}
	if !validCounts(remaining) {
		return zero, false, ErrCohort
	}
	if thin || (remaining.Eligible != 0 && !aboveFloor(remaining)) ||
		(len(in.Observed) == 0 && in.FinancialCohort.Eligible != 0) {
		return pub, true, nil
	}
	pub.State = Published
	pub.Cells = append(make([]CountryCell, 0, len(in.Observed)), in.Observed...)
	sort.Slice(pub.Cells, func(i, j int) bool { return pub.Cells[i].Country < pub.Cells[j].Country })
	return pub, true, nil
}

func clonePublication(p Publication) Publication {
	if p.Cells != nil {
		p.Cells = append(make([]CountryCell, 0, len(p.Cells)), p.Cells...)
	}
	return p
}

func validCounts(c Counts) bool { return c.Booked >= 0 && c.Eligible >= c.Booked }

func aboveFloor(c Counts) bool {
	return c.Booked >= MinimumPerOutcome && c.Eligible-c.Booked >= MinimumPerOutcome
}

func validAsset(asset string) bool {
	switch asset {
	case "BNB", "ETH", "GRAM", "TRX", "USDC", "USDT":
		return true
	default:
		return false
	}
}
