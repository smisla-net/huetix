package orderhttp

import (
	"strconv"
	"testing"
	"time"
)

func TestGuestPriceLimitsPeerAndProcess(t *testing.T) {
	var prices guestPrices
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 18; i++ {
		if !prices.admit("same-peer", now) {
			t.Fatal("peer quota rejected early")
		}
	}
	if prices.admit("same-peer", now) {
		t.Fatal("peer quota did not constrain repeated guest quotes")
	}
	for i := 0; i < 102; i++ {
		if !prices.admit(strconv.Itoa(i), now) {
			t.Fatal("process quota rejected early")
		}
	}
	if prices.admit("another-peer", now) || !prices.admit("same-peer", now.Add(time.Minute)) {
		t.Fatal("process quota not enforced or next window remained limited")
	}
}
