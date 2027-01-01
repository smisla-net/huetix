package owner

import (
	"bytes"
	"encoding/csv"
	"errors"
	"net/http"
	"slices"
	"testing"
)

func TestMerchantReportCSVExactOptIn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		accept []string
		csv    bool
	}{
		{name: "default"},
		{name: "explicit", accept: []string{"text/csv"}, csv: true},
		{name: "case and HTTP whitespace", accept: []string{" \tText/CSV\t "}, csv: true},
		{name: "json", accept: []string{"application/json"}},
		{name: "wildcard", accept: []string{"*/*"}},
		{name: "partial wildcard", accept: []string{"text/*"}},
		{name: "quality even 1", accept: []string{"text/csv;q=1"}},
		{name: "quality even 0", accept: []string{"text/csv;q=0"}},
		{name: "parameter", accept: []string{"text/csv; charset=utf-8"}},
		{name: "list", accept: []string{"text/csv, application/json"}},
		{name: "repeated", accept: []string{"text/csv", "text/csv"}},
		{name: "non-ASCII media type", accept: []string{"text/cſv"}},
		{name: "non-http whitespace", accept: []string{"\u00a0text/csv"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := make(http.Header)
			for _, value := range tc.accept {
				h.Add("Accept", value)
			}
			if got := wantsMerchantReportCSV(h); got != tc.csv {
				t.Fatalf("wants CSV = %t, want %t", got, tc.csv)
			}
		})
	}
}

func TestMerchantReportCSVExactBytesAndNoPartialExport(t *testing.T) {
	const big = "184467440737095516160000000000000001"
	const decimal = "184467440737095516.160000000000000001"
	first := reportTotal{Method: "usdt.bep20", Network: "bsc", Asset: "USDT", Decimals: 18,
		InvoiceCount: 1, InvoicedAtomic: big, InvoicedAmount: decimal,
		PaymentCount: 1, PaidAtomic: big, PaidAmount: decimal}
	second := reportTotal{Method: "usdt.ton", Network: "ton", Asset: "USDT", Decimals: 6,
		InvoicedAtomic: "0", InvoicedAmount: "0", PaymentCount: 2, PaidAtomic: "7", PaidAmount: "0.000007"}
	data := merchantReportData{
		From: "2026-12-07T00:00:00.000001Z", To: "2026-12-08T00:00:00Z",
		InvoiceTimeBasis: "created_at", PaymentTimeBasis: "verified_block_inclusion",
		Coverage:                  "simple_m0_linked_finalized_effects",
		Excludes:                  []string{"legacy_installations", "manual_marks_without_payment_effect", "unmatched_transfers"},
		DelegatedEthereumEvidence: true, Totals: []reportTotal{first, second},
	}
	decode := func(value merchantReportData) [][]string {
		t.Helper()
		payload, err := encodeMerchantReportCSV(value)
		if err != nil || !bytes.HasSuffix(payload, []byte("\r\n")) || bytes.HasPrefix(payload, []byte{0xef, 0xbb, 0xbf}) {
			t.Fatalf("invalid CSV encoding: %v", err)
		}
		got, err := csv.NewReader(bytes.NewReader(payload)).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	matrix := decode(data)
	if len(matrix) != 3 || !slices.Equal(matrix[0], merchantReportCSVFields[:]) ||
		!slices.Equal(matrix[1], []string{"total", data.From, data.To, data.InvoiceTimeBasis, data.PaymentTimeBasis,
			data.Coverage, "legacy_installations;manual_marks_without_payment_effect;unmatched_transfers", "true",
			"usdt.bep20", "bsc", "USDT", "18", "1", big, decimal, "1", big, decimal}) ||
		!slices.Equal(matrix[2][8:], []string{"usdt.ton", "ton", "USDT", "6", "0", "0", "0", "2", "7", "0.000007"}) {
		t.Fatalf("wrong exact CSV records: %v", matrix)
	}
	data.Totals = nil
	matrix = decode(data)
	if len(matrix) != 2 || matrix[1][0] != "empty" || matrix[1][1] != data.From ||
		matrix[1][2] != data.To || !slices.Equal(matrix[1][8:], make([]string, 10)) {
		t.Fatalf("empty file lost scope or invented monetary rows: %v", matrix)
	}
	for _, prefix := range []string{"=", "+", "-", "@", "\t", "\r", "\n", " =", "＝", "\ufeff"} {
		data.Totals = []reportTotal{first, second}
		data.Totals[1].PaidAmount = prefix + "1"
		if payload, err := encodeMerchantReportCSV(data); len(payload) != 0 || !errors.Is(err, errReportEvidence) {
			t.Errorf("unexpected field %q made bytes %q or err %v instead of refusing the whole file", prefix, payload, err)
		}
	}
	data.Totals = []reportTotal{first, second}
	data.Totals[1].Method = "unreviewed.method"
	if payload, err := encodeMerchantReportCSV(data); len(payload) != 0 || !errors.Is(err, errReportEvidence) {
		t.Fatalf("unexpected method wrote a partial export: %q %v", payload, err)
	}
}
