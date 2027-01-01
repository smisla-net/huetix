package orderstore

import (
	"math/big"
	"regexp"

	"github.com/shopspring/decimal"
)

const (
	TRONAmountPolicy  = "tron-asset-cent-allocation-v1"
	TRONMaxAdjustment = 100
)

var tronRateLexeme = regexp.MustCompile(`^[0-9]{1,32}(\.[0-9]{1,32})?$`)

// TRONBaseCents calculates round-half-up once, from the exact price and rate.
// DivRound on a pre-rounded quotient could turn a value just below a half cent
// into a tie. The integer remainder below makes that boundary explicit.
func TRONBaseCents(priceUSD, rateUSDPerAsset string) (*big.Int, error) {
	return fixedBaseCents(priceUSD, rateUSDPerAsset)
}

// fixedBaseCents is shared by six-decimal stablecoin amount allocators.
func fixedBaseCents(priceUSD, rateUSDPerAsset string) (*big.Int, error) {
	return fixedOfferUnits(priceUSD, rateUSDPerAsset, 2)
}
func fixedOfferUnits(priceUSD, rateUSDPerAsset string, digits int32) (*big.Int, error) {
	price, err := normalizePrice(priceUSD)
	if err != nil || !tronRateLexeme.MatchString(rateUSDPerAsset) {
		return nil, ErrInvalid
	}
	rate, err := decimal.NewFromString(rateUSDPerAsset)
	if err != nil || !rate.IsPositive() {
		return nil, ErrInvalid
	}
	scaled := new(big.Rat).Quo(price.Shift(digits).Rat(), rate.Rat())
	cents, rem := new(big.Int), new(big.Int)
	cents.QuoRem(scaled.Num(), scaled.Denom(), rem)
	if rem.Lsh(rem, 1).Cmp(scaled.Denom()) >= 0 {
		cents.Add(cents, big.NewInt(1))
	}
	if cents.Sign() == 0 {
		cents.SetInt64(1)
	}
	return cents, nil
}

// TRONPayableRaw converts exact asset cents to millionths (USDT or sun).
// It does not round historical observations. USDT is uint256; TRX positive int64.
func TRONPayableRaw(method string, baseCents *big.Int, adjustment int64) (string, error) {
	if baseCents == nil || baseCents.Sign() <= 0 || adjustment < 0 || adjustment > TRONMaxAdjustment {
		return "", ErrInvalid
	}
	raw := new(big.Int).Add(baseCents, big.NewInt(adjustment))
	raw.Mul(raw, big.NewInt(10_000))
	switch method {
	case "usdt.trc20":
		if raw.BitLen() > 256 {
			return "", ErrAmountCapacity
		}
	case "tron.trx":
		if !raw.IsInt64() {
			return "", ErrAmountCapacity
		}
	default:
		return "", ErrInvalid
	}
	return raw.String(), nil
}
