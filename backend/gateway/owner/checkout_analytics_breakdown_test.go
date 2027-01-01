package owner

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestCheckoutAnalyticsBreakdownQuery(t *testing.T) {
	const dayRange = "from=2024-08-01T00:00:00Z&to=2024-09-01T00:00:00Z"
	const subday = "from=2024-08-01T12:00:00Z&to=2024-08-02T12:00:00Z"
	for _, c := range []struct {
		name, query     string
		breakdown, pass bool
	}{
		{"stock", subday, false, true},
		{"exact UTC day boundaries", dayRange + "&breakdown=day_method_v1", true, true},
		{"subday", subday + "&breakdown=day_method_v1", false, false},
		{"unknown", dayRange + "&breakdown=unknown", false, false},
		{"duplicated", dayRange + "&breakdown=day_method_v1&breakdown=day_method_v1", false, false},
		{"extra filter", dayRange + "&breakdown=day_method_v1&method=usdt.bep20", false, false},
		{"over cap", strings.ReplaceAll(dayRange, "09-01", "09-02") + "&breakdown=day_method_v1", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, _, selected, ok := checkoutAnalyticsRange(c.query)
			if selected != c.breakdown || ok != c.pass {
				t.Fatal("unexpected approval or selection")
			}
		})
	}
}

func TestCheckoutAnalyticsBreakdownWireChecks(t *testing.T) {
	from := time.Date(2024, time.August, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 0, 2)
	a := checkoutAnalyticsBreakdownRow{UTCDay: "2024-08-01", Method: "usdc.bep20", EligibleInvoices: 1}
	b := checkoutAnalyticsBreakdownRow{UTCDay: "2024-08-01", Method: "usdt.bep20", EligibleInvoices: 2, BookedInvoices: 1}
	c := checkoutAnalyticsBreakdownRow{UTCDay: "2024-08-02", Method: "usdt.trc20", EligibleInvoices: 1, BookedInvoices: 1, CallbackACKRecordedInvoices: 1}
	full := checkoutAnalyticsData{EligibleInvoices: 4, BookedInvoices: 2, CallbackACKRecordedInvoices: 1}
	encode := func(rows ...checkoutAnalyticsBreakdownRow) []byte {
		raw, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	data, err := decodeCheckoutAnalyticsBreakdown(encode(a, b, c), full, from, to)
	if err != nil || data.Kind != checkoutAnalyticsBreakdownV1 || len(data.Rows) != 3 ||
		data.Rows[1].CallbackACKNotRecordedInvoices != 1 || data.Rows[2].CallbackACKNotRecordedInvoices != 0 {
		t.Fatal("valid exact breakdown refused or wrong ACK semantics")
	}
	empty, err := decodeCheckoutAnalyticsBreakdown([]byte("[]"), checkoutAnalyticsData{}, from, to)
	if err != nil || empty.Rows == nil || len(empty.Rows) != 0 {
		t.Fatal("valid zero cohort not retained as an empty array")
	}
	outOfRange := c
	outOfRange.UTCDay = "2024-08-03"
	invalidMethod := a
	invalidMethod.Method = "unsupported"
	bogusACK := a
	bogusACK.CallbackACKRecordedInvoices = 1
	for label, raw := range map[string][]byte{
		"null":      []byte("null"),
		"overflow":  []byte(strings.Repeat(" ", 128<<10) + "[]"),
		"duplicate": encode(a, a, b, c),
		"reordered": encode(b, a, c),
		"partial":   encode(a, b),
		"boundary":  encode(a, b, outOfRange),
		"method":    encode(invalidMethod, b, c),
		"ack":       encode(bogusACK, b, c),
	} {
		t.Run(label, func(t *testing.T) {
			if valid, err := decodeCheckoutAnalyticsBreakdown(raw, full, from, to); err == nil || valid != nil {
				t.Fatal("missing or invalid facts were accepted")
			}
		})
	}
}
