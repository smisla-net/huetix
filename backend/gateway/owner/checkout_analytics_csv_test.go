package owner

import (
	"bytes"
	"encoding/csv"
	"net/http"
	"strings"
	"testing"
)

func checkoutAnalyticsCSVFixture() checkoutAnalyticsData {
	return checkoutAnalyticsData{
		From: "2024-08-01T00:00:00Z", To: "2024-08-03T00:00:00Z", AsOf: "2024-08-04T10:11:12.123456Z",
		CohortBasis: "invoice_created_at_utc", Coverage: "simple_m0_locally_recorded_verified_booked_facts",
		EligibleInvoices: 4, BookedInvoices: 2, CallbackACKRecordedInvoices: 1, CallbackACKNotRecordedInvoices: 1,
		CheckoutReady: checkoutReadyAnalytics{State: "not_instrumented"},
		Breakdown: &checkoutAnalyticsBreakdown{Kind: checkoutAnalyticsBreakdownV1, Rows: []checkoutAnalyticsBreakdownRow{
			{UTCDay: "2024-08-01", Method: "usdt.bep20", EligibleInvoices: 3, BookedInvoices: 2,
				CallbackACKRecordedInvoices: 1, CallbackACKNotRecordedInvoices: 1},
			{UTCDay: "2024-08-02", Method: "ton.gram", EligibleInvoices: 1},
		}},
	}
}

func TestCheckoutAnalyticsExportHonestUnknowns(t *testing.T) {
	data := checkoutAnalyticsCSVFixture()
	csvRows := func(v checkoutAnalyticsData) [][]string {
		t.Helper()
		out, err := encodeCheckoutAnalyticsCSV(v)
		if err != nil || !bytes.HasSuffix(out, []byte("\r\n")) {
			t.Fatalf("expected bounded CSV: %v", err)
		}
		rows, err := csv.NewReader(bytes.NewReader(out)).ReadAll()
		if err != nil || len(rows) != 4 || len(rows[0]) != 16 {
			t.Fatalf("unexpected export shape: %v", err)
		}
		return rows
	}
	rows := csvRows(data)
	header := strings.Join(rows[0], ",")
	if !strings.HasSuffix(header, "checkout_ready_state,checkout_ready_invoice_count,original_currency_state,original_currency") {
		t.Fatal("coverage distinctions must be readable without a UI")
	}
	if got := strings.Join(rows[1][6:], ","); got != ",,4,2,1,1,not_instrumented,,not_in_cohort_view," {
		t.Fatalf("unexpected unmeasured total: %q", got)
	}
	if got := strings.Join(rows[2][6:], ","); got != "2024-08-01,usdt.bep20,3,2,1,1,not_measured_for_breakdown,,not_in_cohort_view," {
		t.Fatalf("unexpected first invoice cohort: %q", got)
	}
	if got := strings.Join(rows[3][6:], ","); got != "2024-08-02,ton.gram,1,0,0,0,not_measured_for_breakdown,,not_in_cohort_view," {
		t.Fatalf("unexpected zero-booking row: %q", got)
	}

	data.CheckoutReady = checkoutReadyAnalytics{State: "unknown"}
	unknown := csvRows(data)
	if unknown[1][12] != "unknown" || unknown[1][13] != "" ||
		strings.Join(unknown[1][14:], ",") != "not_in_cohort_view," ||
		strings.Join(rows[2], ",") != strings.Join(unknown[2], ",") ||
		strings.Join(rows[3], ",") != strings.Join(unknown[3], ",") {
		t.Fatal("unavailable optional observation must not imply zero or bucket data")
	}

	count := int64(1)
	data.CheckoutReady = checkoutReadyAnalytics{State: "observed_lower_bound", Count: &count}
	selected := csvRows(data)
	if selected[1][12] != "observed_lower_bound" || selected[1][13] != "1" ||
		strings.Join(rows[2], ",") != strings.Join(selected[2], ",") ||
		strings.Join(rows[3], ",") != strings.Join(selected[3], ",") {
		t.Fatal("optional whole-range observation must never populate any breakdown row")
	}
}

func TestCheckoutAnalyticsExportEmptyCohortIsNotZeroVisits(t *testing.T) {
	data := checkoutAnalyticsCSVFixture()
	data.EligibleInvoices, data.BookedInvoices = 0, 0
	data.CallbackACKRecordedInvoices, data.CallbackACKNotRecordedInvoices = 0, 0
	data.Breakdown.Rows = data.Breakdown.Rows[:0]
	out, err := encodeCheckoutAnalyticsCSV(data)
	rows, csvErr := csv.NewReader(bytes.NewReader(out)).ReadAll()
	if err != nil || csvErr != nil || len(rows) != 2 || rows[1][0] != "total" ||
		strings.Join(rows[1][8:], ",") != "0,0,0,0,not_instrumented,,not_in_cohort_view," {
		t.Fatalf("empty finance cohort is neither incomplete nor zero visits: %v / %v", err, csvErr)
	}
}

func TestCheckoutAnalyticsExportRefusesPartialEvidence(t *testing.T) {
	const limit = checkoutAnalyticsMaxBreakdownRows
	for _, test := range []struct {
		name   string
		change func(*checkoutAnalyticsData)
	}{
		{"unselected", func(d *checkoutAnalyticsData) { d.Breakdown = nil }},
		{"mode", func(d *checkoutAnalyticsData) { d.Breakdown.Kind = "next" }},
		{"missing_rows", func(d *checkoutAnalyticsData) { d.Breakdown.Rows = nil }},
		{"too_many_rows", func(d *checkoutAnalyticsData) { d.Breakdown.Rows = make([]checkoutAnalyticsBreakdownRow, limit+1) }},
		{"wrong_day_order", func(d *checkoutAnalyticsData) { r := d.Breakdown.Rows; r[0], r[1] = r[1], r[0] }},
		{"noncanonical_window", func(d *checkoutAnalyticsData) { d.From = "2024-08-01T00:00:01Z" }},
		{"other_time_basis", func(d *checkoutAnalyticsData) { d.CohortBasis = "verified_block_inclusion" }},
		{"bad_snapshot", func(d *checkoutAnalyticsData) { d.AsOf = "2024-08-04T10:11:12+00:00" }},
		{"unsafe_method", func(d *checkoutAnalyticsData) { d.Breakdown.Rows[0].Method = "=unsafe" }},
		{"unbalanced_counts", func(d *checkoutAnalyticsData) { d.BookedInvoices++ }},
		{"unbalanced_acked_row", func(d *checkoutAnalyticsData) { d.Breakdown.Rows[0].CallbackACKNotRecordedInvoices = 0 }},
		{"unbalanced_acked_total", func(d *checkoutAnalyticsData) { d.CallbackACKNotRecordedInvoices = 0 }},
		{"fabricated_ready_zero", func(d *checkoutAnalyticsData) { v := int64(0); d.CheckoutReady.Count = &v }},
		{"fabricated_unknown_count", func(d *checkoutAnalyticsData) {
			v := int64(1)
			d.CheckoutReady = checkoutReadyAnalytics{State: "unknown", Count: &v}
		}},
		{"fabricated_ready_full", func(d *checkoutAnalyticsData) {
			v := d.EligibleInvoices + 1
			d.CheckoutReady = checkoutReadyAnalytics{State: "observed_lower_bound", Count: &v}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			d := checkoutAnalyticsCSVFixture()
			test.change(&d)
			if out, err := encodeCheckoutAnalyticsCSV(d); out != nil || err != errCheckoutAnalyticsEvidence {
				t.Fatalf("evidence refusal must not publish even a partial CSV: %v", err)
			}
		})
	}
}

func TestCheckoutAnalyticsExportNegotiation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		selected bool
		values   []string
		want     bool
	}{
		{"exact", true, []string{"text/csv"}, true},
		{"usual_case_and_ows", true, []string{" Text/Csv "}, true},
		{"not_selected", false, []string{"text/csv"}, false},
		{"json_default", true, nil, false},
		{"two_headers", true, []string{"text/csv", "text/csv"}, false},
		{"list", true, []string{"text/csv, application/json"}, false},
		{"weighted", true, []string{"text/csv;q=1.0"}, false},
		{"wildcard", true, []string{"*/*"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			for _, value := range tc.values {
				h.Add("Accept", value)
			}
			if wantsCheckoutAnalyticsCSV(tc.selected, h) != tc.want {
				t.Fatal("unexpected representation")
			}
		})
	}
}
