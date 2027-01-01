package gateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBNBReserveRequiresOwnPacingBudget(t *testing.T) {
	wallet := "0x" + strings.Repeat("a", 40)
	dir := t.TempDir()
	p := filepath.Join(dir, "reserve")
	if err := os.WriteFile(p, []byte("https://reserve.example.com/path\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"", "0", "-1", "+8", "08", "8 ", "13"} {
		rps, ok := bnbConfiguredRPS(raw)
		if ok || rps != 0 {
			t.Fatalf("unapproved budget parsed: %q", raw)
		}
		if source, err := readBNBReserve(p, "https://primary.example.com", wallet, rps); source != nil || err == nil {
			t.Fatal("unpaced reserve constructed")
		}
	}
	for _, raw := range []string{"1", "8", "12"} {
		rps, ok := bnbConfiguredRPS(raw)
		if !ok {
			t.Fatal("valid rate refused")
		}
		if source, err := readBNBReserve(p, "https://primary.example.com", wallet, rps); source == nil || err != nil {
			t.Fatal("valid paced reserve unavailable", err)
		}
	}
	if source, err := readBNBReserve(p, "https://RESERVE.example.com.:8443", wallet, 8); source != nil || err == nil {
		t.Fatal("same hostname not independent")
	}
}
