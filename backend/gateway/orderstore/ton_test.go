package orderstore

import "testing"

func TestNativeTONQuoteRoundsOnlyUpToNano(t *testing.T) {
	for _, v := range []struct{ usd, rate, raw, amount string }{
		{"1.00", "3", "333333334", "0.333333334"},
		{"1.00", "1", "1000000000", "1"},
		{"0.01", "1000000000000", "1", "0.000000001"},
		{"12.30", "0.70", "17571428572", "17.571428572"},
		{"9007199254740992.01", "1", "9007199254740992010000000", "9007199254740992.01"},
	} {
		raw, amount, err := CalculateTONNativeQuote(v.usd, v.rate)
		if err != nil || raw != v.raw || amount != v.amount {
			t.Fatalf("%+v -> %s %s %v", v, raw, amount, err)
		}
	}
	for _, v := range []struct{ price, rate string }{{"1", "0"}, {"1", "1e2"}, {"1", "0.000000000000000000000000000000000000000000001"}, {"0", "3"}} {
		if _, _, err := CalculateTONNativeQuote(v.price, v.rate); err == nil {
			t.Fatal("unexpected quote", v)
		}
	}
}
