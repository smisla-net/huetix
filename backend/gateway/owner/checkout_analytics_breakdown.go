package owner

import (
	"encoding/json"
	"net/url"
	"strings"
	"time"
)

const checkoutAnalyticsBreakdownV1 = "day_method_v1"

const checkoutAnalyticsBreakdownSelect = `
 , (SELECT COALESCE(jsonb_agg(jsonb_build_object(
      'utc_day', to_char(utc_day, 'YYYY-MM-DD'), 'method', method,
      'eligible_invoices', eligible, 'booked_invoices', booked,
      'callback_ack_recorded_invoices', acknowledged
    ) ORDER BY utc_day, method COLLATE "C"), '[]'::jsonb)
    FROM (
      SELECT (k.created_at AT TIME ZONE 'UTC')::date AS utc_day, k.method,
        count(DISTINCT k.trade_id) AS eligible,
        count(DISTINCT k.trade_id) FILTER (WHERE f.trade_id IS NOT NULL) AS booked,
        count(DISTINCT k.trade_id) FILTER (WHERE f.state='delivered' AND f.delivered_at IS NOT NULL) AS acknowledged
      FROM cohort k
      LEFT JOIN callbacks f ON (f.project_id,f.trade_id)=(k.project_id,k.trade_id)
      GROUP BY 1,2
    ) buckets)
`

type checkoutAnalyticsBreakdown struct {
	Kind string                          `json:"kind"`
	Rows []checkoutAnalyticsBreakdownRow `json:"rows"`
}

type checkoutAnalyticsBreakdownRow struct {
	UTCDay                         string `json:"utc_day"`
	Method                         string `json:"method"`
	EligibleInvoices               int64  `json:"eligible_invoices"`
	BookedInvoices                 int64  `json:"booked_invoices"`
	CallbackACKRecordedInvoices    int64  `json:"callback_ack_recorded_invoices"`
	CallbackACKNotRecordedInvoices int64  `json:"callback_ack_not_recorded_invoices"`
}

func checkoutAnalyticsRange(raw string) (from, to time.Time, breakdown, ok bool) {
	if len(raw) > 240 {
		return from, to, false, false
	}
	query, err := url.ParseQuery(raw)
	if err != nil {
		return from, to, false, false
	}
	mode, selected := query["breakdown"]
	if !selected {
		from, to, ok = reportRange(raw)
		return from, to, false, ok
	}
	if len(mode) != 1 || mode[0] != checkoutAnalyticsBreakdownV1 {
		return from, to, false, false
	}
	query.Del("breakdown")
	from, to, ok = reportRange(query.Encode())
	// This selected view is at most 31 whole UTC days. The original
	// aggregate still accepts all canonical stock sub-day ranges.
	if !ok || !from.Equal(from.Truncate(24*time.Hour)) || !to.Equal(to.Truncate(24*time.Hour)) ||
		from.Year() < 1 || to.Year() > 9999 {
		return time.Time{}, time.Time{}, false, false
	}
	return from, to, true, true
}

func addCheckoutAnalyticsBreakdown(query string) (string, error) {
	const columns = "-- OPTIONAL_CHECKOUT_ANALYTICS_COLUMNS"
	const breakdown = "-- OPTIONAL_CHECKOUT_ANALYTICS_BREAKDOWN"
	if strings.Count(query, columns) != 1 || strings.Count(query, breakdown) != 1 {
		return "", errCheckoutAnalyticsEvidence
	}
	query = strings.Replace(query, columns, ",o.created_at,o.method", 1)
	return strings.Replace(query, breakdown, checkoutAnalyticsBreakdownSelect, 1), nil
}

// 31 whole UTC days times the ten admitted stock methods. Future rails
// require an explicit scope review rather than a larger implicit export.
const checkoutAnalyticsMaxBreakdownRows = 310

func decodeCheckoutAnalyticsBreakdown(raw []byte, full checkoutAnalyticsData, from, to time.Time) (*checkoutAnalyticsBreakdown, error) {
	var rows []checkoutAnalyticsBreakdownRow
	if len(raw) == 0 || len(raw) > (128<<10) || json.Unmarshal(raw, &rows) != nil ||
		!checkoutAnalyticsBreakdownConsistent(rows, full, from, to) {
		return nil, errCheckoutAnalyticsEvidence
	}
	for i := range rows {
		r := &rows[i]
		r.CallbackACKNotRecordedInvoices = r.BookedInvoices - r.CallbackACKRecordedInvoices
	}
	return &checkoutAnalyticsBreakdown{Kind: checkoutAnalyticsBreakdownV1, Rows: rows}, nil
}

func checkoutAnalyticsBreakdownConsistent(rows []checkoutAnalyticsBreakdownRow, full checkoutAnalyticsData, from, to time.Time) bool {
	if rows == nil || len(rows) > checkoutAnalyticsMaxBreakdownRows {
		return false
	}
	const layout = "2006-01-02"
	eligible, booked, ack := full.EligibleInvoices, full.BookedInvoices, full.CallbackACKRecordedInvoices
	var lastDay, lastMethod string
	for _, r := range rows {
		day, err := time.Parse(layout, r.UTCDay)
		_, knownMethod := reportRails[r.Method]
		if err != nil || day.Format(layout) != r.UTCDay || day.Before(from) || !day.Before(to) ||
			!knownMethod || r.UTCDay < lastDay || (r.UTCDay == lastDay && r.Method <= lastMethod) ||
			r.EligibleInvoices <= 0 || r.BookedInvoices < 0 || r.CallbackACKRecordedInvoices < 0 ||
			r.BookedInvoices > r.EligibleInvoices || r.CallbackACKRecordedInvoices > r.BookedInvoices ||
			r.EligibleInvoices > eligible || r.BookedInvoices > booked || r.CallbackACKRecordedInvoices > ack {
			return false
		}
		eligible -= r.EligibleInvoices
		booked -= r.BookedInvoices
		ack -= r.CallbackACKRecordedInvoices
		lastDay, lastMethod = r.UTCDay, r.Method
	}
	return eligible == 0 && booked == 0 && ack == 0
}
