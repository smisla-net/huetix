package owner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/checkoutgeo"
)

func TestCheckoutCountryFiltersReadOneFixedCohort(t *testing.T) {
	q := "week=2026-12-07&asset=USDT"
	for _, test := range []struct {
		text    string
		country string
	}{
		{q, ""}, {q + "&country=DE", "DE"}, {q + "&country=unknown", "unknown"},
	} {
		got, ok := parseCheckoutCountryFilters(test.text)
		if !ok || got.week.Location() != time.UTC || got.week.Format(time.DateOnly) != "2026-12-07" ||
			got.asset != "USDT" || got.country != test.country {
			t.Fatal("exact closed-week filter was not preserved")
		}
	}
	for _, bad := range []string{
		"", "asset=USDT", "week=2026-12-07", q + "&country=", q + "&asset=USDC", q + "&country=DE&country=US",
		q + "&from=2026-12-07", q + "&country=DE,US", q + "&country=de", q + "&country=DE%00",
		"week=2026-12-08&asset=USDT", "week=2026-12-07&asset=ALL", "week=2026-12-07T00%3A00%3A00Z&asset=USDT",
		q + strings.Repeat("a", 100),
	} {
		if _, ok := parseCheckoutCountryFilters(bad); ok {
			t.Fatal("ambiguous or arbitrarily sliced cohort was accepted")
		}
	}
}

func TestCheckoutCountryProjectionNoTotalsOrImplicitZero(t *testing.T) {
	f, ok := parseCheckoutCountryFilters("week=2026-12-07&asset=USDT")
	if !ok {
		t.Fatal("fixture")
	}
	k := checkoutgeo.CohortKey{
		Installation: [16]byte{1}, ProjectID: "prj_" + strings.Repeat("a", 32),
		WeekUTC: f.week, Asset: f.asset,
	}
	cutoff := f.week.Add(14 * 24 * time.Hour)
	pub := checkoutgeo.Publication{
		Key: k, Cutoff: cutoff, SnapshotAt: cutoff.Add(time.Minute), State: checkoutgeo.Published,
		Cells: []checkoutgeo.CountryCell{
			{Country: "DE", Counts: checkoutgeo.Counts{Eligible: 24, Booked: 12}},
			{Country: checkoutgeo.UnknownCountry, Counts: checkoutgeo.Counts{Eligible: 23, Booked: 11}},
		},
	}
	ctx := context.Background()
	read := func(ctx context.Context, key checkoutgeo.CohortKey) (checkoutgeo.Publication, bool, error) {
		if ctx.Err() != nil || key != k {
			t.Fatal("changed the project, asset or read key based on country")
		}
		return pub, true, nil
	}

	off := checkoutCountryResponse(f, false)
	wire, err := json.Marshal(off)
	if err != nil || off.State != "off" || off.Settings.IPCountryCapture != "off" || off.Settings.Writable ||
		off.Settings.FirstPartyPseudonym != "off" || off.Settings.RawIPPersistence != "not_supported" ||
		off.Settings.BrowserFingerprint != "not_supported" || !bytes.Contains(wire, []byte(`"cells":null`)) {
		t.Fatal("OFF exposed a measurement or advertised tracking")
	}
	unknown, err := readCheckoutCountryResponse(ctx, f, k, func(context.Context, checkoutgeo.CohortKey) (checkoutgeo.Publication, bool, error) {
		return checkoutgeo.Publication{}, false, nil
	})
	if err != nil || unknown.State != "unknown" || unknown.Cells != nil || unknown.SnapshotAt != nil {
		t.Fatal("missing frozen publication interpreted as observed zero")
	}

	released, err := readCheckoutCountryResponse(ctx, f, k, read)
	wire, wireErr := json.Marshal(released)
	if err != nil || wireErr != nil || released.State != "available" || released.Asset != "USDT" ||
		released.Settings.IPCountryCapture != "unknown" || len(released.Cells) != 2 ||
		released.Cells[0] != (checkoutCountryCellV1{"DE", 24, 12}) || released.Cells[1].Country != "unknown" ||
		bytes.Contains(wire, []byte("totals")) || bytes.Contains(wire, []byte("project_id")) ||
		bytes.Contains(wire, []byte("coverage_revision")) || bytes.Contains(wire, []byte("callback_ack")) {
		t.Fatal("released aggregate mixed payment/Ready or exposed its complement")
	}

	f.country = "GB"
	empty, err := readCheckoutCountryResponse(ctx, f, k, read)
	wire, wireErr = json.Marshal(empty)
	if err != nil || wireErr != nil || empty.State != "available" || len(empty.Cells) != 0 ||
		!bytes.Contains(wire, []byte(`"cells":[]`)) {
		t.Fatal("filter changed the scope or reported an invented country")
	}

	// Protect the full released set even if the caller filters out the cell.
	pub.Cells[0].Counts.Booked = 3
	if held, err := readCheckoutCountryResponse(ctx, f, k, read); !errors.Is(err, errCheckoutCountryAnalytics) || held.Cells != nil {
		t.Fatal("malformed supposedly frozen small cell did not hold the entire response")
	}
	pub.State, pub.Cells = checkoutgeo.NotPublished, nil
	for _, country := range []string{"", "DE", "GB", "unknown"} {
		f.country = country
		held, err := readCheckoutCountryResponse(ctx, f, k, read)
		if err != nil || held.State != "not_published" || held.Cells != nil ||
			held.SnapshotAt != nil || held.EvidenceCutoff != nil {
			t.Fatal("withheld snapshot could be probed using country filters")
		}
	}
	pub.Key.ProjectID = "prj_" + strings.Repeat("b", 32)
	if _, err := readCheckoutCountryResponse(ctx, f, k, read); !errors.Is(err, errCheckoutCountryAnalytics) {
		t.Fatal("wrong-project readback was accepted")
	}
}
