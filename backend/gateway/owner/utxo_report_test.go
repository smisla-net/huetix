package owner

import "testing"

func TestBitcoinReportRange(t *testing.T) {
	const valid = "from=2026-11-30T00:00:00Z&to=2026-12-31T00:00:00Z"
	for _, test := range []struct {
		raw  string
		want bool
	}{
		{valid, true},
		{"from=2026-11-29T00:00:00Z&to=2026-12-31T00:00:00Z", false},
		{"from=2026-11-30T00:00:01Z&to=2026-12-01T00:00:00Z", false},
		{"from=2026-11-30T00:00:00Z&to=2026-11-30T00:00:00Z", false},
		{valid + "&from=2026-11-29T00:00:00Z", false},
		{valid + "&network=bitcoin:regtest", false},
	} {
		if _, _, ok := bitcoinReportRange(test.raw); ok != test.want {
			t.Errorf("bitcoinReportRange(%q) = %t, want %t", test.raw, ok, test.want)
		}
	}
}
