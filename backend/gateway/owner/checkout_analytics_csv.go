package owner

import (
	"bytes"
	"encoding/csv"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const checkoutAnalyticsCSVDisposition = `attachment; filename="huetix-project-checkout-analytics-v1.csv"`

func wantsCheckoutAnalyticsCSV(selected bool, header http.Header) bool {
	return selected && wantsMerchantReportCSV(header)
}

// encodeCheckoutAnalyticsCSV formats one already authorized scoped snapshot.
// It must not be used to combine independently read projects or time bases.
// Original invoice currency/amounts belong to the separate verified
// original-currency report; a day/method count cannot attribute either.
// This helper performs no queries, collection, or HTTP registration.
func encodeCheckoutAnalyticsCSV(data checkoutAnalyticsData) ([]byte, error) {
	if data.CohortBasis != "invoice_created_at_utc" ||
		data.Coverage != "simple_m0_locally_recorded_verified_booked_facts" ||
		len(data.From) != len("2006-01-02T15:04:05Z") || len(data.To) != len(data.From) ||
		len(data.AsOf) < len(data.From) || len(data.AsOf) > len("2006-01-02T15:04:05.999999999Z") ||
		data.Breakdown == nil || data.Breakdown.Kind != checkoutAnalyticsBreakdownV1 {
		return nil, errCheckoutAnalyticsEvidence
	}
	from, to, selected, ok := checkoutAnalyticsRange(url.Values{
		"from": {data.From}, "to": {data.To}, "breakdown": {checkoutAnalyticsBreakdownV1},
	}.Encode())
	asOf, err := time.Parse(time.RFC3339Nano, data.AsOf)
	if !ok || !selected || err != nil || asOf.IsZero() || asOf.UTC().Format(time.RFC3339Nano) != data.AsOf ||
		!checkoutAnalyticsBreakdownConsistent(data.Breakdown.Rows, data, from, to) ||
		data.CallbackACKNotRecordedInvoices != data.BookedInvoices-data.CallbackACKRecordedInvoices {
		return nil, errCheckoutAnalyticsEvidence
	}

	readyCount := ""
	number := func(n int64) string { return strconv.FormatInt(n, 10) }
	switch data.CheckoutReady.State {
	case "not_instrumented", "unknown":
		if data.CheckoutReady.Count != nil {
			return nil, errCheckoutAnalyticsEvidence
		}
	case "observed_lower_bound":
		n := data.CheckoutReady.Count
		if n == nil || *n <= 0 || *n > data.EligibleInvoices {
			return nil, errCheckoutAnalyticsEvidence
		}
		readyCount = number(*n)
	default:
		return nil, errCheckoutAnalyticsEvidence
	}

	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	w.UseCRLF = true
	if err := w.Write([]string{"row_kind", "from_utc", "to_utc", "as_of_utc", "cohort_basis", "coverage",
		"utc_day", "method", "eligible_invoices", "booked_invoices", "callback_ack_recorded_invoices",
		"callback_ack_not_recorded_invoices", "checkout_ready_state", "checkout_ready_invoice_count",
		"original_currency_state", "original_currency"}); err != nil {
		return nil, err
	}
	write := func(kind, day, method string, eligible, booked, ack, noACK int64, readyState, ready string) error {
		row := []string{kind, data.From, data.To, data.AsOf, data.CohortBasis, data.Coverage, day, method,
			number(eligible), number(booked), number(ack), number(noACK),
			readyState, ready, "not_in_cohort_view", ""}
		for _, value := range row {
			if value != "" && !merchantReportCSVScalar.MatchString(value) {
				return errCheckoutAnalyticsEvidence
			}
		}
		return w.Write(row)
	}
	if err := write("total", "", "", data.EligibleInvoices, data.BookedInvoices, data.CallbackACKRecordedInvoices,
		data.CallbackACKNotRecordedInvoices, data.CheckoutReady.State, readyCount); err != nil {
		return nil, err
	}
	for _, row := range data.Breakdown.Rows {
		if row.CallbackACKNotRecordedInvoices != row.BookedInvoices-row.CallbackACKRecordedInvoices {
			return nil, errCheckoutAnalyticsEvidence
		}
		if err := write("day_method", row.UTCDay, row.Method, row.EligibleInvoices, row.BookedInvoices,
			row.CallbackACKRecordedInvoices, row.CallbackACKNotRecordedInvoices, "not_measured_for_breakdown", ""); err != nil {
			return nil, err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, err
	}
	if buf.Len() > 128<<10 {
		return nil, errCheckoutAnalyticsEvidence
	}
	return buf.Bytes(), nil
}
