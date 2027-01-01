package fiatamount

import "math/big"

const (
	AED Currency = "AED"
	AUD Currency = "AUD"
	BHD Currency = "BHD"
	BYN Currency = "BYN"
	CAD Currency = "CAD"
	CHF Currency = "CHF"
	CLP Currency = "CLP"
	CZK Currency = "CZK"
	DKK Currency = "DKK"
	HKD Currency = "HKD"
	INR Currency = "INR"
	KRW Currency = "KRW"
	KWD Currency = "KWD"
	KZT Currency = "KZT"
	NOK Currency = "NOK"
	NZD Currency = "NZD"
	OMR Currency = "OMR"
	PLN Currency = "PLN"
	SAR Currency = "SAR"
	SEK Currency = "SEK"
	SGD Currency = "SGD"
	TRY Currency = "TRY"
	UAH Currency = "UAH"
	VND Currency = "VND"
)

// ManualMaxAdjustmentV2 is an upper bound of this saved matching contract,
// not a default or a substitute for the project's exact smaller bound.
const ManualMaxAdjustmentV2 uint16 = 4

// The approved ordinary currencies are one immutable denomination table in
// this version. Minor units follow ISO 4217 Maintenance Agency SIX List One
// (published XML dated 2026-09-17; mirrored snapshot Git blob
// 1b8df1bec436592b955286d4e39c72518be9e444). Not a source/rate allowlist.
// Freeze this table once any V2 order is issued; later ISO changes require a
// compatible new saved contract, not reinterpretation of historical orders.
func manualDenominationsV2() [30]Denomination {
	return [30]Denomination{
		{USD, 2}, {EUR, 2}, {CHF, 2}, {GBP, 2}, {JPY, 0},
		{CNY, 2}, {RUB, 2}, {UAH, 2}, {BYN, 2}, {KZT, 2},
		{PLN, 2}, {CZK, 2}, {NOK, 2}, {SEK, 2}, {DKK, 2},
		{AUD, 2}, {CAD, 2}, {NZD, 2}, {SGD, 2}, {HKD, 2},
		{INR, 2}, {TRY, 2}, {AED, 2}, {SAR, 2}, {KWD, 3},
		{BHD, 3}, {OMR, 3}, {KRW, 0}, {VND, 0}, {CLP, 0},
	}
}

// ManualDenominationsV2 returns a detached ordered list for the common manual
// feature, independently of provider eligibility or installation readiness.
func ManualDenominationsV2() []Denomination {
	d := manualDenominationsV2()
	return d[:]
}

func LookupManualDenominationV2(code Currency) (Denomination, bool) {
	for _, d := range manualDenominationsV2() {
		if d.Currency == code {
			return d, true
		}
	}
	return Denomination{}, false
}

// ManualBSCUSDTPairV2 identifies the only rail of this contract, including
// the canonical network and token. It does not enable any pair on a router.
func ManualBSCUSDTPairV2(code Currency) (Pair, error) {
	if _, ok := LookupManualDenominationV2(code); !ok {
		return Pair{}, ErrUnsupportedPair
	}
	return Pair{
		Fiat: code, Method: BSCUSDTMethod, ChainID: BSCUSDTChainID, TokenContract: BSCUSDTContract,
		AssetDecimals: BSCUSDTDecimals, Direction: FiatPerAsset,
	}, nil
}

// ManualAmountV2 is an exact positive original price in its own denomination.
// It is not a translation to USD and has no float, ambient locale or rate.
type ManualAmountV2 struct {
	currency Currency
	minor    string
}

func (m ManualAmountV2) Currency() Currency { return m.currency }
func (m ManualAmountV2) Minor() string      { return m.minor }
func (m ManualAmountV2) Scale() uint8 {
	d, _ := LookupManualDenominationV2(m.currency)
	return d.MinorUnits
}
func (m ManualAmountV2) Decimal() string {
	return formatMinor(m.minor, int(m.Scale()))
}

// ParseManualAmountV2 accepts positive exact ASCII decimal input with at most
// 29 whole digits. It never rounds overprecision; e.g. JPY permits no dot.
func ParseManualAmountV2(code Currency, value string) (ManualAmountV2, error) {
	d, ok := LookupManualDenominationV2(code)
	if !ok {
		return ManualAmountV2{}, ErrUnsupportedCurrency
	}
	p := int(d.MinorUnits)
	n, frac, ok := positiveDecimal(value, maxFiatIntDigits, p, maxFiatIntDigits+p)
	if !ok {
		return ManualAmountV2{}, ErrInvalidAmount
	}
	n.Mul(n, pow10(p-frac))
	return ManualAmountV2{currency: code, minor: n.String()}, nil
}

// ParseManualMinorV2 accepts the exact integer spelling stored for the
// denomination. It is also used for project policy bound/domain checks.
func ParseManualMinorV2(code Currency, minor string) (ManualAmountV2, error) {
	d, ok := LookupManualDenominationV2(code)
	if !ok {
		return ManualAmountV2{}, ErrUnsupportedCurrency
	}
	if _, ok := positiveInteger(minor, maxFiatIntDigits+int(d.MinorUnits)); !ok {
		return ManualAmountV2{}, ErrInvalidAmount
	}
	return ManualAmountV2{currency: code, minor: minor}, nil
}

// ManualQuoteV2 has no provider/session/reservation capability. Candidate uses
// the same rail amount/atomic rendering as earlier typed fixed-fiat orders.
type ManualQuoteV2 struct {
	original ManualAmountV2
	stock    Quote
}

func (q ManualQuoteV2) Original() ManualAmountV2 { return q.original }
func (q ManualQuoteV2) AppliedRate() string      { return q.stock.AppliedRate() }
func (q ManualQuoteV2) BaseAsset() string        { return q.stock.BaseAsset() }
func (q ManualQuoteV2) AdjustmentCap() uint16    { return q.stock.AdjustmentCap() }
func (q ManualQuoteV2) Candidate(step uint16) (Candidate, error) {
	return q.stock.Candidate(step)
}

// CalculateManualV2 uses the same exact half-up rational kernel for all
// admitted denominations: minor*10^(rate scale + asset scale) divided by
// mantissa*10^fiatScale. The rate string is fiat per one USDT (max 64 digits);
// the asset quantum is 0.01 USDT, not 10^-fiatScale. No hidden minimum or
// fallback rate. Callers still must verify authority and reserve the exact
// (chain, token, recipient, raw) key shared with legacy and other currencies.
func CalculateManualV2(a ManualAmountV2, in RateInput, p Policy) (ManualQuoteV2, error) {
	var zero ManualQuoteV2
	pair, err := ManualBSCUSDTPairV2(a.currency)
	if err != nil || in.Pair != pair {
		return zero, ErrUnsupportedPair
	}
	fiatPlaces := int(a.Scale())
	limit := maxFiatIntDigits + fiatPlaces
	minor, ok := positiveInteger(a.minor, limit)
	if !ok {
		return zero, ErrInvalidAmount
	}
	minMinor, loAmount := positiveInteger(p.MinFiatMinor, limit)
	maxMinor, hiAmount := positiveInteger(p.MaxFiatMinor, limit)
	minRate, minScale, loRate := rate(p.MinFiatPerAsset)
	maxRate, maxScale, hiRate := rate(p.MaxFiatPerAsset)
	if !loAmount || !hiAmount || !loRate || !hiRate || minMinor.Cmp(maxMinor) > 0 ||
		cmpDecimal(minRate, minScale, maxRate, maxScale) > 0 || p.MaxAdjustmentCents > ManualMaxAdjustmentV2 {
		return zero, ErrInvalidPolicy
	}
	if minor.Cmp(minMinor) < 0 || minor.Cmp(maxMinor) > 0 {
		return zero, ErrAmountBounds
	}
	mantissa, rateScale, ok := rate(in.FiatPerAsset)
	if !ok {
		return zero, ErrInvalidRate
	}
	if cmpDecimal(mantissa, rateScale, minRate, minScale) < 0 ||
		cmpDecimal(mantissa, rateScale, maxRate, maxScale) > 0 {
		return zero, ErrRateBounds
	}

	cents := roundAssetCents(minor, fiatPlaces, mantissa, rateScale)
	if cents.Sign() <= 0 {
		return zero, ErrBelowQuantum
	}
	upper := new(big.Int).Add(cents, new(big.Int).SetUint64(uint64(p.MaxAdjustmentCents)))
	raw, ok := assetRawFromCents(upper, pair.AssetDecimals)
	if !ok || raw.BitLen() > 256 {
		return zero, ErrAtomicOverflow
	}
	return ManualQuoteV2{original: a, stock: Quote{
		rate: in.FiatPerAsset, baseCents: cents.String(), maxAdjustment: p.MaxAdjustmentCents,
	}}, nil
}
