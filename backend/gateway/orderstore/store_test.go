package orderstore

import (
	"testing"

	"github.com/shopspring/decimal"
)

func TestCentAllocationExactHalfUpAndMinimum(t *testing.T) {
	for _, tc := range []struct{ price, rate, want string }{
		{"1", "8.001", "0.12"},
		{"1", "8", "0.13"},
		{"1", "7.999", "0.13"},
		{"0.01", "8", "0.01"},
		{"12.30", "0.999233", "12.31"},
	} {
		price, err := normalizePrice(tc.price)
		if err != nil {
			t.Fatalf("price %q: %v", tc.price, err)
		}
		got := baseAmount(price, decimal.RequireFromString(tc.rate)).StringFixed(2)
		if got != tc.want {
			t.Errorf("%s USD at %s USD/USDT: %s USDT, want %s", tc.price, tc.rate, got, tc.want)
		}
	}
	for _, price := range []string{"0.00", "00.01", ".01", "1e0", "1.001", " 1"} {
		if _, err := normalizePrice(price); err == nil {
			t.Errorf("accepted %q", price)
		}
	}
}
