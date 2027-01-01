package orderhttp

import (
	"strings"
	"testing"
	"time"
)

func TestShowcaseCatalog(t *testing.T) {
	day := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	snapshot := demoHistory(day, 9*time.Hour)
	if len(snapshot.Projects) != 3 || len(snapshot.Orders) < 100 {
		t.Fatal("empty showcase")
	}
	ids := map[string]bool{}
	trades := map[string]bool{}
	now := day.Add(9 * time.Hour)
	if len(snapshot.Pinned) != 6 {
		t.Fatal("incomplete pinned examples")
	}
	for _, row := range append(snapshot.Orders, snapshot.Pinned...) {
		if ids[row.ID] || row.CreatedAt.After(day.Add(9*time.Hour)) {
			t.Fatal("bad catalog entry", row.ID)
		}
		ids[row.ID] = true
		if trades[row.Trade] || !validTradeID(row.Trade) ||
			(row.Status == "paid") != (row.IncludedAt != nil) ||
			row.IncludedAt != nil && (row.IncludedAt.Before(row.CreatedAt) || !row.IncludedAt.Before(row.ExpiresAt) || row.IncludedAt.After(now)) ||
			row.Status == "pending" && !row.ExpiresAt.After(now) || row.Status == "expired" && row.ExpiresAt.After(now) {
			t.Fatal("inconsistent order history", row.ID)
		}
		trades[row.Trade] = true
		if row.Method == "tron.trx" {
			if _, fraction, _ := strings.Cut(row.CryptoAmount, "."); len(fraction) > 6 {
				t.Fatal("TRX precision", row.CryptoAmount)
			}
		}
	}
}

func TestShowcaseNativeAmounts(t *testing.T) {
	// Saved example valuations have a separate public native-amount field.
	for _, tc := range []struct {
		method string
		cents  int
		want   string
	}{
		{"usdt.bep20", 1250, "12.5"},
		{"bitcoin.btc", 95000, "0.01"},
		{"ethereum.eth", 310000, "1"},
		{"tron.trx", 2800, "100"},
		{"tron.trx", 900, "32.142857"},
	} {
		if got := showcaseCryptoAmount(tc.method, tc.cents); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.method, got, tc.want)
		}
	}
	snapshot := demoHistory(time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC), 9*time.Hour)
	for _, order := range snapshot.Orders {
		if order.CryptoAmount == "" || order.CryptoAmount == "0" {
			t.Fatalf("missing positive native amount for %q", order.ID)
		}
	}
}
