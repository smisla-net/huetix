package owner

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
)

func TestManualFiatDraftChecksTheOrdinaryAmountDomain(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	capCents := uint16(2)
	input := manualFiatDraftInput{
		Rate: "10", Minimum: "1", Maximum: "100", MinRate: "9", MaxRate: "11", Adjustment: &capCents,
		StartsAt: "2026-12-12T10:00:00Z", ExpiresAt: "2026-12-12T11:00:00Z",
	}
	for _, denom := range fiatamount.ManualDenominationsV2() {
		t.Run(string(denom.Currency), func(t *testing.T) {
			out, ok := previewManualFiatDraft(denom, input, now)
			if !ok || out.Saved || out.Fiat != denom.Currency || out.MinorUnits != denom.MinorUnits ||
				out.Minimum.BaseUSDT != "0.10" || out.Maximum.BaseUSDT != "10.00" ||
				out.Minimum.Minor != "1"+strings.Repeat("0", int(denom.MinorUnits)) {
				t.Fatalf("unexpected exact draft result: %#v", out)
			}
		})
	}
	for _, tc := range []struct {
		currency fiatamount.Currency
		mutate   func(*manualFiatDraftInput)
	}{
		{fiatamount.JPY, func(r *manualFiatDraftInput) { r.Minimum = "1.0" }},
		{fiatamount.UAH, func(r *manualFiatDraftInput) { r.Minimum = "0.01" }},
		{fiatamount.KWD, func(r *manualFiatDraftInput) { r.Minimum = "1.0001" }},
		{fiatamount.CNY, func(r *manualFiatDraftInput) { r.Rate = "11.01" }},
		{fiatamount.USD, func(r *manualFiatDraftInput) { r.ExpiresAt = r.StartsAt }},
		{fiatamount.BYN, func(r *manualFiatDraftInput) { r.StartsAt = "2026-12-12T08:59:59Z" }},
		{fiatamount.EUR, func(r *manualFiatDraftInput) { r.StartsAt = "2026-12-12T13:00:00+03:00" }},
		{fiatamount.KZT, func(r *manualFiatDraftInput) { bad := uint16(5); r.Adjustment = &bad }},
	} {
		denom, _ := fiatamount.LookupManualDenominationV2(tc.currency)
		bad := input
		tc.mutate(&bad)
		if _, ok := previewManualFiatDraft(denom, bad, now); ok {
			t.Fatalf("invalid %s draft treated as valid", tc.currency)
		}
	}
}

func TestManualFiatDraftAcceptsOnlyExactEditableFields(t *testing.T) {
	const good = `{"fiat_per_usdt":"10","min_fiat":"1.00","max_fiat":"100.00","min_fiat_per_usdt":"9","max_fiat_per_usdt":"11","starts_at":"2026-12-12T10:00:00Z","expires_at":"2026-12-12T11:00:00Z","max_adjustment_cents":0}`
	for _, tc := range []struct {
		raw string
		ok  bool
	}{
		{good, true},
		{strings.Replace(good, `"starts_at"`, `"ſtarts_at"`, 1), false},
		{strings.Replace(good, `"min_fiat":"1.00"`, `"min_fiat":1.00`, 1), false},
		{strings.Replace(good, `"max_adjustment_cents":0`, `"max_adjustment_cents":null`, 1), false},
		{strings.Replace(good, `"max_fiat":"100.00"`, `"max_fiat":"100.00","max_fiat":"200.00"`, 1), false},
		{strings.Replace(good, `"max_fiat":"100.00"`, `"project_revision":"chosen-by-browser"`, 1), false},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/draft-preview", strings.NewReader(tc.raw))
		c.Request.Header.Set("Content-Type", "application/json")
		var in manualFiatDraftInput
		if seen := decodeManualFiatDraft(c, &in); seen != tc.ok {
			t.Fatal("draft field admission mismatch")
		}
	}
}
