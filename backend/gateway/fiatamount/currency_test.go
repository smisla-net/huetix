package fiatamount

import (
	"errors"
	"fmt"
	"math/big"
	"strings"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/ethrail"
)

func TestCurrencyDenominationIsSeparateFromPaymentPolicy(t *testing.T) {
	want := [6]Denomination{{USD, 2}, {RUB, 2}, {EUR, 2}, {CNY, 2}, {GBP, 2}, {JPY, 0}}
	got := Denominations()
	if len(got) != len(want) {
		t.Fatal("denomination roster drifted")
	}
	got[0] = Denomination{}
	if Denominations()[0] != want[0] {
		t.Fatal("caller retained writable catalog state")
	}
	for i, d := range want {
		t.Run(string(d.Currency), func(t *testing.T) {
			fromLookup, ok := LookupDenomination(d.Currency)
			if !ok || fromLookup != d || Denominations()[i] != d {
				t.Fatal("denomination description drifted")
			}
			limit := strings.Repeat("9", 29)
			input, minor, fixed := "1.2", "120", "1.20"
			if d.MinorUnits == 0 {
				input, minor, fixed = "1", "1", "1"
			}
			amount, err := ParseCurrencyAmount(d.Currency, input)
			if err != nil || amount.Currency() != d.Currency || amount.Minor() != minor || amount.Decimal() != fixed {
				t.Fatalf("exact %s money: %#v %v", d.Currency, amount, err)
			}
			maximum, err := ParseCurrencyAmount(d.Currency, limit)
			if err != nil || maximum.Minor() != limit+strings.Repeat("0", int(d.MinorUnits)) {
				t.Fatal("29 integral digits were not retained")
			}
			for _, bad := range []string{"", "0", "00", "01", "+1", "-1", "1e0", "1,000", "1 000",
				"１", "1.", ".1", " 1", "1 ", "1.001", limit + "0"} {
				if _, err := ParseCurrencyAmount(d.Currency, bad); !errors.Is(err, ErrInvalidAmount) {
					t.Fatalf("noncanonical amount %q: %v", bad, err)
				}
			}
			if d.MinorUnits == 0 {
				for _, bad := range []string{"1.0", "1.00", "100.5"} {
					if _, err := ParseCurrencyAmount(d.Currency, bad); !errors.Is(err, ErrInvalidAmount) {
						t.Fatalf("zero-scale fraction accepted: %q", bad)
					}
				}
			}
			if d.Currency == USD || d.Currency == RUB {
				old, err := ParseAmount(d.Currency, input)
				if err != nil || old != amount {
					t.Fatal("same legacy/RUB amount did not reuse denomination codec")
				}
				return
			}
			if _, err := ParseAmount(d.Currency, "1"); !errors.Is(err, ErrUnsupportedPair) {
				t.Fatal("an unapproved denomination reached old rail input")
			}
			if _, err := BSCUSDTPair(d.Currency); !errors.Is(err, ErrUnsupportedPair) {
				t.Fatal("arithmetic metadata declared a market")
			}
			forged := Pair{d.Currency, BSCUSDTMethod, BSCUSDTChainID, BSCUSDTContract, BSCUSDTDecimals, FiatPerAsset}
			if _, err := Calculate(amount, RateInput{forged, "1"}, Policy{}); !errors.Is(err, ErrUnsupportedPair) {
				t.Fatal("an unapproved denomination reached old rail conversion")
			}
		})
	}
	for _, code := range []Currency{"", "rub", "jpy", " CHF", "USDT", "JPY ", "RUR", "RMB", "ABC"} {
		if d, ok := LookupDenomination(code); ok || d != (Denomination{}) {
			t.Fatalf("unsupported denomination %q discovered", code)
		}
		if _, err := ParseCurrencyAmount(code, "1"); !errors.Is(err, ErrUnsupportedCurrency) {
			t.Fatalf("unsupported denomination %q did not refuse", code)
		}
	}
	if (Amount{}).Decimal() != "" {
		t.Fatal("zero amount gained payment text")
	}
}

func TestUSDRUBSharedKernelMatchesIndependentRationalOracle(t *testing.T) {
	rules := Policy{MinFiatMinor: "1", MaxFiatMinor: strings.Repeat("9", 31),
		MinFiatPerAsset: "0.01", MaxFiatPerAsset: "1000", MaxAdjustmentCents: 100}
	for _, fiat := range []Currency{USD, RUB} {
		pair, err := BSCUSDTPair(fiat)
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range []string{"0.01", "0.49", "0.50", "1", "1.2", "1234.56", strings.Repeat("9", 29) + ".99"} {
			a, err := ParseAmount(fiat, value)
			if err != nil {
				t.Fatal(err)
			}
			for _, price := range []string{"0.01", "1", "3.3333333333333333", "7.99999999999999999999999", "8",
				"8.00000000000000000000001", "100", "200", "200.000000000000000001", "1000"} {
				tested, err := Calculate(a, RateInput{pair, price}, rules)
				f, _ := new(big.Rat).SetString(value)
				r, _ := new(big.Rat).SetString(price)
				x := new(big.Rat).Quo(f, r)
				x.Mul(x, big.NewRat(100, 1))
				x.Add(x, big.NewRat(1, 2))
				base := new(big.Int).Quo(x.Num(), x.Denom())
				asText := func(n *big.Int) string {
					d, rem := new(big.Int), new(big.Int)
					d.QuoRem(n, big.NewInt(100), rem)
					return fmt.Sprintf("%s.%02d", d.String(), rem.Int64())
				}
				if base.Sign() == 0 {
					if !errors.Is(err, ErrBelowQuantum) {
						t.Fatalf("%s %s/%s: lost below-quantum gate: %v", fiat, value, price, err)
					}
					continue
				}
				if err != nil || tested.BaseAsset() != asText(base) || tested.AppliedRate() != price || tested.Fiat() != a {
					t.Fatalf("%s %s/%s: incompatible base/rate: %v", fiat, value, price, err)
				}
				for _, step := range []uint16{0, 1, 100} {
					o, err := tested.Candidate(step)
					offset := big.NewInt(int64(step))
					final := new(big.Int).Add(base, offset)
					raw := new(big.Int).Mul(final, big.NewInt(10_000_000_000_000_000))
					if err != nil || o.BaseAsset != asText(base) || o.AdjustmentAsset != asText(offset) ||
						o.PayableAsset != asText(final) || o.PayableRaw != raw.String() {
						t.Fatalf("%s %s/%s adjustment %d: incompatible asset: %v", fiat, value, price, step, err)
					}
				}
			}
		}
	}
}

func TestPrivateKernelKeepsJPYAndStockAssetAtomicUnitsIndependent(t *testing.T) {
	asset, ok := ethrail.Lookup(ethrail.USDT)
	if !ok || asset.Contract != ethrail.USDTContract || asset.Decimals() != 6 {
		t.Fatal("stock Ethereum USDT encoding drifted")
	}
	usdtBSC, err := BSCUSDTPair(RUB)
	if err != nil || usdtBSC.AssetDecimals != 18 || usdtBSC.TokenContract != BSCUSDTContract {
		t.Fatal("stock BSC USDT encoding drifted")
	}
	for _, x := range []struct {
		code                         Currency
		price, rate, cents, bep, erc string
	}{
		{JPY, "1001", "200", "501", "5010000000000000000", "5010000"},
		{JPY, "1", "200", "1", "10000000000000000", "10000"},
		{JPY, "1", "200.00001", "0", "0", "0"},
		{EUR, "12.34", "1.2", "1028", "10280000000000000000", "10280000"},
		{CNY, "12.34", "1.2", "1028", "10280000000000000000", "10280000"},
		{GBP, "12.34", "1.2", "1028", "10280000000000000000", "10280000"},
	} {
		d, ok := LookupDenomination(x.code)
		a, err := ParseCurrencyAmount(x.code, x.price)
		operand, scale, valid := rate(x.rate)
		minor, parsed := new(big.Int).SetString(a.Minor(), 10)
		if !ok || err != nil || !valid || !parsed {
			t.Fatal("bad fixture")
		}
		c := roundAssetCents(minor, int(d.MinorUnits), operand, scale)
		atomicBSC, b := assetRawFromCents(c, usdtBSC.AssetDecimals)
		atomicETH, e := assetRawFromCents(c, int(asset.Decimals()))
		if !b || !e || c.String() != x.cents || atomicBSC.String() != x.bep || atomicETH.String() != x.erc {
			t.Fatalf("%s amount %s on exact stock encodings did not match", x.code, x.price)
		}
	}
}
