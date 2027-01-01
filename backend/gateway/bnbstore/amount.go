package bnbstore

import (
	"errors"
	"math/big"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
)

const (
	NativeAmountPolicy   = "bsc-bnb-rounded-up-reserve-v1"
	NativeQuoteSource    = "kraken-spot-bnb-usd-v1"
	NativeMinimumUSD     = "0.01"
	NativeQuantumBNB     = "0.00000001"
	NativeQuantumWei     = int64(10000000000)
	nativeDisplayScale   = int64(100000000)
	nativeDisplayDigits  = 8
	maxNativeAdjustments = int64(100)
	nativeQuoteMaxAge    = 5 * time.Minute
)

var (
	ErrNativePrice    = errors.New("invalid BNB invoice USD amount")
	ErrNativeQuote    = errors.New("invalid or unavailable BNB invoice quote")
	ErrNativeCapacity = errors.New("no BNB amount available within the approved bounds")
)

// NativeQuote mirrors the asset-qualified provider evidence without depending
// on a shared issuer or importing an unreleased runtime integration.
type NativeQuote struct {
	Method          string
	RateUSDPerAsset string
	SourceVersion   string
	ObservedAt      time.Time
}

// NativeTerms and NativeAmount must be frozen together on new issuance. Do not
// reconstruct them from a live quote on a retry or during later settlement.
type NativeTerms struct {
	PriceUSD, RateUSDPerBNB, QuoteSourceVersion, AmountPolicy string
	QuoteObservedAt                                           time.Time
}

type NativeAmount struct {
	BaseBNB, AdjustmentBNB, PayableBNB string
	BaseWei, AdjustmentWei, PayableWei string
}

type NativeAmountPlan struct {
	terms NativeTerms
	base  *big.Int // exact number of 10^10-wei quanta, never exposed or mutated
	count int64
}

// PlanBNBAmounts makes a pure candidate list. Minimum price is one USD cent;
// round price/rate upward to the 10^10-wei quantum. Then try up to 100 additional
// quanta without exceeding the uint256 ceiling or increasing the US-dollar
// equivalent by more than the lesser of one cent and 10% of price. The caller
// must reserve the chosen candidate in its common authorization transaction.
func PlanBNBAmounts(priceUSD string, quote NativeQuote, now time.Time) (NativeAmountPlan, error) {
	usd, ok := positiveNativeDecimal(priceUSD, 32, 2)
	if !ok || usd.Cmp(big.NewRat(1, 100)) < 0 {
		return NativeAmountPlan{}, ErrNativePrice
	}
	whole, fraction, _ := strings.Cut(priceUSD, ".")
	canonicalUSD := whole + "." + fraction + strings.Repeat("0", 2-len(fraction))
	if len(canonicalUSD) > 32 {
		return NativeAmountPlan{}, ErrNativePrice
	}

	rate, ok := positiveNativeDecimal(quote.RateUSDPerAsset, 64, -1)
	_, offset := quote.ObservedAt.Zone()
	if !ok || quote.Method != bnbsource.Method || quote.SourceVersion != NativeQuoteSource ||
		now.IsZero() || quote.ObservedAt.IsZero() || offset != 0 || quote.ObservedAt.After(now) ||
		now.Sub(quote.ObservedAt) > nativeQuoteMaxAge {
		return NativeAmountPlan{}, ErrNativeQuote
	}

	base := toQuanta(new(big.Rat).Quo(usd, rate), true)
	maxExtraUSD := new(big.Rat).Quo(usd, big.NewRat(10, 1))
	oneCent := big.NewRat(1, 100)
	if maxExtraUSD.Cmp(oneCent) > 0 {
		maxExtraUSD = oneCent
	}
	boundedUSD := new(big.Rat).Add(usd, maxExtraUSD)
	limitByUSD := toQuanta(new(big.Rat).Quo(boundedUSD, rate), false)
	limitByCount := new(big.Int).Add(base, big.NewInt(maxNativeAdjustments))
	maxRaw, _ := new(big.Int).SetString(maxWei, 10) // same uint256 ceiling as native observations
	limitByProtocol := maxRaw.Quo(maxRaw, big.NewInt(NativeQuantumWei))
	limit := limitByUSD
	for _, other := range []*big.Int{limitByCount, limitByProtocol} {
		if other.Cmp(limit) < 0 {
			limit = other
		}
	}
	if base.Sign() <= 0 || limit.Cmp(base) < 0 {
		return NativeAmountPlan{}, ErrNativeCapacity
	}
	count := new(big.Int).Sub(limit, base).Int64() + 1 // bounded above by 101
	return NativeAmountPlan{
		terms: NativeTerms{PriceUSD: canonicalUSD, RateUSDPerBNB: quote.RateUSDPerAsset,
			QuoteSourceVersion: quote.SourceVersion, AmountPolicy: NativeAmountPolicy, QuoteObservedAt: quote.ObservedAt.UTC()},
		base: base, count: count,
	}, nil
}

func (p NativeAmountPlan) Terms() NativeTerms { return p.terms }

// Candidates returns a copy ordered from least to greatest amount. Some quote
// and price combinations have fewer than 101 candidates because of the cap.
func (p NativeAmountPlan) Candidates() []NativeAmount {
	if p.count == 0 {
		return nil
	}
	all := make([]NativeAmount, 0, p.count)
	for i := int64(0); i < p.count; i++ {
		all = append(all, p.amount(i))
	}
	return all
}

func (p NativeAmountPlan) amount(i int64) NativeAmount {
	extra := big.NewInt(i)
	total := new(big.Int).Add(p.base, extra)
	return NativeAmount{
		BaseBNB: displayQuanta(p.base), AdjustmentBNB: displayQuanta(extra), PayableBNB: displayQuanta(total),
		BaseWei: rawWei(p.base), AdjustmentWei: rawWei(extra), PayableWei: rawWei(total),
	}
}

func toQuanta(bnb *big.Rat, ceil bool) *big.Int {
	num := new(big.Int).Mul(bnb.Num(), big.NewInt(nativeDisplayScale))
	q, remainder := new(big.Int), new(big.Int)
	q.QuoRem(num, bnb.Denom(), remainder)
	if ceil && remainder.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	return q
}

func rawWei(quanta *big.Int) string {
	return new(big.Int).Mul(quanta, big.NewInt(NativeQuantumWei)).String()
}

func displayQuanta(quanta *big.Int) string {
	s := quanta.String()
	if len(s) <= nativeDisplayDigits {
		s = strings.Repeat("0", nativeDisplayDigits+1-len(s)) + s
	}
	decimalAt := len(s) - nativeDisplayDigits
	fraction := strings.TrimRight(s[decimalAt:], "0")
	if fraction == "" {
		return s[:decimalAt]
	}
	return s[:decimalAt] + "." + fraction
}

func positiveNativeDecimal(input string, maxLen, maxFraction int) (*big.Rat, bool) {
	if input == "" || len(input) > maxLen {
		return nil, false
	}
	integer, fraction, dot := strings.Cut(input, ".")
	if integer == "" || (len(integer) > 1 && integer[0] == '0') ||
		(dot && (fraction == "" || (maxFraction >= 0 && len(fraction) > maxFraction))) {
		return nil, false
	}
	for _, segment := range []string{integer, fraction} {
		for i := range segment {
			if segment[i] < '0' || segment[i] > '9' {
				return nil, false
			}
		}
	}
	rat, ok := new(big.Rat).SetString(input)
	return rat, ok && rat.Sign() > 0
}
