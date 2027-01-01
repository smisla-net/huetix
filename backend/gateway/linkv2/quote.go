package linkv2

import (
	"errors"
	"math/big"
	"regexp"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
)

var ErrQuote = errors.New("invalid or expired payment link quote")

// ManualBSCMethod versions the internal allocation contract inside saved JSON
// and signed tickets. An earlier redeemer rejects this reference-method value.
const ManualBSCMethod = "usdt.bep20/manual-cent-v1"

// Quote captures the reviewed fiat amount and the exact rates used to
// compute a USD invoice price. It contains no payment or settlement result.
type Quote struct {
	Currency           string  `json:"currency"`
	Amount             string  `json:"amount"`
	Minor              string  `json:"minor"`
	Rate               string  `json:"rate"`
	Method             string  `json:"method"`
	USD                string  `json:"usd"`
	USDPrice           string  `json:"usd_price"`
	Source             string  `json:"source"`
	Observed           string  `json:"observed"`
	Scale              int     `json:"scale"`
	MaxAdjustmentCents *uint16 `json:"max_adjustment_cents,omitempty"`
}

// Buyer and callback payloads retain their original price schema.
func (q Quote) Published() Quote {
	if q.Method == ManualBSCMethod {
		q.Method = fiatamount.BSCUSDTMethod
	}
	q.MaxAdjustmentCents = nil
	return q
}

var (
	usdAmount       = regexp.MustCompile(`^(0|[1-9][0-9]{0,28})\.[0-9]{2}$`)
	referenceMethod = regexp.MustCompile(`^(usdt\.(bep20|erc20|trc20|ton)|usdc\.(bep20|erc20)|bsc\.bnb|ton\.gram|tron\.trx|ethereum\.eth|bitcoin\.btc|litecoin\.ltc)$`)
	priceDecimal    = regexp.MustCompile(`^(0|[1-9][0-9]{0,89})(\.[0-9]{1,76})?$`)
	quoteSource     = regexp.MustCompile(`^[a-zA-Z0-9._:/+-]{1,240}$`)
)

// Validate checks immutable quote arithmetic without deciding whether a
// ticket is still fresh. The owner verifies lifetime during link creation.
func (q Quote) Validate() error {
	if q.Method == ManualBSCMethod {
		if _, err := q.ManualBSCAllocation(); err != nil {
			return ErrQuote
		}
	} else if q.MaxAdjustmentCents != nil {
		return ErrQuote
	}
	if q.Source == "identity" && q.Method == "" {
		if !usdAmount.MatchString(q.USD) || q.USD == "0.00" || q != usdQuote(q.USD) {
			return ErrQuote
		}
		return nil
	}
	amount, err := fiatamount.ParseManualAmountV2(fiatamount.Currency(q.Currency), q.Amount)
	if err != nil || amount.Decimal() != q.Amount || amount.Minor() != q.Minor || int(amount.Scale()) != q.Scale {
		return ErrQuote
	}
	price, err := fiatamount.ParseManualAmountV2(fiatamount.USD, q.USD)
	if err != nil || price.Decimal() != q.USD || !referenceMethod.MatchString(q.Published().Method) || !quoteSource.MatchString(q.Source) {
		return ErrQuote
	}
	observed, err := time.Parse(time.RFC3339Nano, q.Observed)
	if err != nil || observed.IsZero() || observed.UTC().Format(time.RFC3339Nano) != q.Observed {
		return ErrQuote
	}
	usd := positiveDecimal(q.USDPrice)
	rate := positiveDecimal(q.Rate)
	if usd == nil || rate == nil {
		return ErrQuote
	}
	original, _ := new(big.Rat).SetString(q.Amount)
	converted := original.Mul(original, usd).Quo(original, rate)
	if converted.FloatString(2) != q.USD {
		return ErrQuote
	}
	return nil
}

// ManualBSCAllocation derives the immutable base and bounded candidate range
// from the original manual fiat quote. Validate also checks its USD valuation.
func (q Quote) ManualBSCAllocation() (fiatamount.ManualQuoteV2, error) {
	var zero fiatamount.ManualQuoteV2
	if q.Method != ManualBSCMethod || q.Currency == "USD" || q.MaxAdjustmentCents == nil ||
		!strings.HasPrefix(q.Source, "manual-rule+") {
		return zero, ErrQuote
	}
	currency := fiatamount.Currency(q.Currency)
	amount, err := fiatamount.ParseManualAmountV2(currency, q.Amount)
	if err != nil {
		return zero, ErrQuote
	}
	pair, err := fiatamount.ManualBSCUSDTPairV2(currency)
	if err != nil {
		return zero, ErrQuote
	}
	return fiatamount.CalculateManualV2(amount, fiatamount.RateInput{Pair: pair, FiatPerAsset: q.Rate}, fiatamount.Policy{
		MinFiatMinor: amount.Minor(), MaxFiatMinor: amount.Minor(),
		MinFiatPerAsset: q.Rate, MaxFiatPerAsset: q.Rate, MaxAdjustmentCents: *q.MaxAdjustmentCents,
	})
}

func positiveDecimal(raw string) *big.Rat {
	if !priceDecimal.MatchString(raw) {
		return nil
	}
	amount, ok := new(big.Rat).SetString(raw)
	if !ok || amount.Sign() <= 0 {
		return nil
	}
	return amount
}
