// Package fiatamount defines unmounted exact fixed-fiat amount arithmetic for
// the first BSC-USDT pilot. It does not authenticate a rate, allocate an
// invoice, reserve an amount, or enable a currency on any existing endpoint.
package fiatamount

import (
	"errors"
	"math/big"
	"strings"
)

const (
	BSCUSDTMethod   = "usdt.bep20"
	BSCUSDTChainID  = 56
	BSCUSDTContract = "0x55d398326f99059ff775485246999027b3197955"
	BSCUSDTDecimals = 18
	FiatPerAsset    = "fiat_per_asset"

	assetQuoteScale   = 2
	maxFiatIntDigits  = 29
	maxRateDigits     = 64
	maxAdjustmentStep = 100
)

var (
	ErrUnsupportedPair = errors.New("fixed fiat pair is unsupported")
	ErrInvalidAmount   = errors.New("invalid exact fixed fiat amount")
	ErrInvalidRate     = errors.New("invalid exact fiat-per-asset rate")
	ErrInvalidPolicy   = errors.New("invalid fixed fiat amount policy")
	ErrAmountBounds    = errors.New("fixed fiat amount is outside policy")
	ErrRateBounds      = errors.New("fiat-per-asset rate is outside policy")
	ErrBelowQuantum    = errors.New("rounded asset amount is below the supported quantum")
	ErrAtomicOverflow  = errors.New("asset amount exceeds the atomic bound")
	ErrAdjustment      = errors.New("asset adjustment is outside policy")
)

// Pair identifies an exact canonical market and unit. Its presence is not
// evidence that a source or either currency is allowed in a deployment.
type Pair struct {
	Fiat          Currency
	Method        string
	ChainID       uint64
	TokenContract string
	AssetDecimals int
	Direction     string
}

func BSCUSDTPair(fiat Currency) (Pair, error) {
	if fiat != USD && fiat != RUB {
		return Pair{}, ErrUnsupportedPair
	}
	return Pair{fiat, BSCUSDTMethod, BSCUSDTChainID, BSCUSDTContract, BSCUSDTDecimals, FiatPerAsset}, nil
}

// Amount is an exact positive invoice amount in the requested fiat. It is
// not a USD valuation of a RUB invoice.
type Amount struct {
	currency Currency
	minor    string
}

func (a Amount) Currency() Currency { return a.currency }
func (a Amount) Minor() string      { return a.minor }
func (a Amount) Decimal() string {
	d, ok := LookupDenomination(a.currency)
	if !ok {
		return ""
	}
	return formatMinor(a.minor, int(d.MinorUnits))
}

// ParseAmount rejects zero (unpriced orders are out of scope), exponent
// notation, signs, leading zeros, and overprecision instead of rounding input.
func ParseAmount(fiat Currency, value string) (Amount, error) {
	if _, err := BSCUSDTPair(fiat); err != nil {
		return Amount{}, err
	}
	return ParseCurrencyAmount(fiat, value)
}

// RateInput is consumed only after the caller has qualified authority,
// source/time, freshness and configuration revisions. These arithmetic
// inputs do not replace those proofs or persist the original snapshot.
type RateInput struct {
	Pair         Pair
	FiatPerAsset string
}

// Policy has no runtime defaults. An authorized policy revision must choose
// positive ordered amount/rate bounds; zero adjustment explicitly forbids
// collision uplift. Units: invoice minor (kopecks for RUB), canonical rate
// decimal (fiat per 1 USDT), and USDT cents (0.01 USDT) for adjustment.
type Policy struct {
	MinFiatMinor, MaxFiatMinor string
	MinFiatPerAsset            string
	MaxFiatPerAsset            string
	MaxAdjustmentCents         uint16
}

// Quote carries the fixed input and exact rounded base, while Candidate
// renders the final amount for one proposed reservation step.
type Quote struct {
	fiat          Amount
	rate          string
	baseCents     string
	maxAdjustment uint16
}

func (q Quote) Fiat() Amount          { return q.fiat }
func (q Quote) AppliedRate() string   { return q.rate }
func (q Quote) BaseAsset() string     { return fixed2(q.baseCents) }
func (q Quote) AdjustmentCap() uint16 { return q.maxAdjustment }

type Candidate struct {
	BaseAsset, AdjustmentAsset, PayableAsset, PayableRaw string
}

// Calculate uses a single rational half-up rounding to the BSC-USDT
// two-decimal matching quantum. A result below one quantum is refused; no
// hidden minimum replaces it. The separate existing USD allocator is not
// migrated or altered by this package.
func Calculate(a Amount, input RateInput, p Policy) (Quote, error) {
	var zero Quote
	pair, err := BSCUSDTPair(a.currency)
	if err != nil || input.Pair != pair {
		return zero, ErrUnsupportedPair
	}
	units, ok := LookupDenomination(a.currency)
	if !ok {
		return zero, ErrUnsupportedPair
	}
	fiatPlaces := int(units.MinorUnits)
	minor, ok := positiveInteger(a.minor, maxFiatIntDigits+fiatPlaces)
	if !ok {
		return zero, ErrInvalidAmount
	}
	minMinor, minOK := positiveInteger(p.MinFiatMinor, maxFiatIntDigits+fiatPlaces)
	maxMinor, maxOK := positiveInteger(p.MaxFiatMinor, maxFiatIntDigits+fiatPlaces)
	minRate, minScale, loOK := rate(p.MinFiatPerAsset)
	maxRate, maxScale, hiOK := rate(p.MaxFiatPerAsset)
	if !minOK || !maxOK || !loOK || !hiOK || minMinor.Cmp(maxMinor) > 0 ||
		cmpDecimal(minRate, minScale, maxRate, maxScale) > 0 || p.MaxAdjustmentCents > maxAdjustmentStep {
		return zero, ErrInvalidPolicy
	}
	if minor.Cmp(minMinor) < 0 || minor.Cmp(maxMinor) > 0 {
		return zero, ErrAmountBounds
	}
	m, scale, ok := rate(input.FiatPerAsset)
	if !ok {
		return zero, ErrInvalidRate
	}
	if cmpDecimal(m, scale, minRate, minScale) < 0 || cmpDecimal(m, scale, maxRate, maxScale) > 0 {
		return zero, ErrRateBounds
	}

	cents := roundAssetCents(minor, fiatPlaces, m, scale)
	if cents.Sign() <= 0 {
		return zero, ErrBelowQuantum
	}
	last := new(big.Int).Add(cents, new(big.Int).SetUint64(uint64(p.MaxAdjustmentCents)))
	raw, ok := assetRawFromCents(last, pair.AssetDecimals)
	if !ok || raw.BitLen() > 256 {
		return zero, ErrAtomicOverflow
	}
	return Quote{fiat: a, rate: input.FiatPerAsset, baseCents: cents.String(), maxAdjustment: p.MaxAdjustmentCents}, nil
}

// Candidate calculates one authorized step, not a reservation or a guess at
// ownership. The existing proper SQL writer must choose/commit the first
// free (chain, contract, recipient, raw) tuple, shared across fiats.
func (q Quote) Candidate(step uint16) (Candidate, error) {
	if q.baseCents == "" || step > q.maxAdjustment {
		return Candidate{}, ErrAdjustment
	}
	base, _ := new(big.Int).SetString(q.baseCents, 10)
	adj := new(big.Int).SetUint64(uint64(step))
	total := new(big.Int).Add(base, adj)
	raw, ok := assetRawFromCents(total, BSCUSDTDecimals)
	if !ok {
		return Candidate{}, ErrAdjustment
	}
	return Candidate{fixed2(q.baseCents), fixed2(adj.String()), fixed2(total.String()), raw.String()}, nil
}

// The private kernel carries fiat denomination precision separately from
// rate precision and the asset's two-decimal matching quantum.
func roundAssetCents(minor *big.Int, fiatPlaces int, mantissa *big.Int, ratePlaces int) *big.Int {
	n := new(big.Int).Mul(minor, pow10(ratePlaces+assetQuoteScale))
	d := new(big.Int).Mul(mantissa, pow10(fiatPlaces))
	cents, rem := new(big.Int), new(big.Int)
	cents.QuoRem(n, d, rem)
	if rem.Lsh(rem, 1).Cmp(d) >= 0 {
		cents.Add(cents, big.NewInt(1))
	}
	return cents
}

func assetRawFromCents(cents *big.Int, atomicPlaces int) (*big.Int, bool) {
	if cents == nil || cents.Sign() < 0 || atomicPlaces < assetQuoteScale || atomicPlaces > BSCUSDTDecimals {
		return nil, false
	}
	return new(big.Int).Mul(cents, pow10(atomicPlaces-assetQuoteScale)), true
}

func rate(s string) (*big.Int, int, bool) {
	return positiveDecimal(s, maxRateDigits, maxRateDigits, maxRateDigits)
}

func positiveInteger(s string, limit int) (*big.Int, bool) {
	m, _, ok := positiveDecimal(s, limit, 0, limit)
	return m, ok
}

func positiveDecimal(s string, maxInt, maxFrac, maxDigits int) (*big.Int, int, bool) {
	if len(s) == 0 || len(s) > maxDigits+1 {
		return nil, 0, false
	}
	integral, fractional, dotted := strings.Cut(s, ".")
	if len(integral) == 0 || len(integral) > maxInt ||
		(len(integral) > 1 && integral[0] == '0') ||
		(dotted && (len(fractional) == 0 || len(fractional) > maxFrac)) ||
		len(integral)+len(fractional) > maxDigits {
		return nil, 0, false
	}
	digits := integral + fractional
	for i := range len(digits) {
		if digits[i] < '0' || digits[i] > '9' {
			return nil, 0, false
		}
	}
	m, ok := new(big.Int).SetString(digits, 10)
	if !ok || m.Sign() <= 0 {
		return nil, 0, false
	}
	return m, len(fractional), true
}

func pow10(n int) *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil)
}

func cmpDecimal(a *big.Int, aScale int, b *big.Int, bScale int) int {
	x := new(big.Int).Mul(a, pow10(bScale))
	y := new(big.Int).Mul(b, pow10(aScale))
	return x.Cmp(y)
}

func fixed2(s string) string { return formatMinor(s, assetQuoteScale) }
