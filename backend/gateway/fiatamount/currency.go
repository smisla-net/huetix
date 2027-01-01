package fiatamount

import (
	"errors"
	"strings"
)

// Currency is an exact uppercase code. A recognized code only determines
// denomination; it does not declare a market, price source or issuance policy.
type Currency string

const (
	USD Currency = "USD"
	RUB Currency = "RUB"
	EUR Currency = "EUR"
	CNY Currency = "CNY"
	GBP Currency = "GBP"
	JPY Currency = "JPY"
)

type Denomination struct {
	Currency   Currency
	MinorUnits uint8
}

var ErrUnsupportedCurrency = errors.New("unsupported fiat denomination")

func denominationTable() [6]Denomination {
	return [6]Denomination{{USD, 2}, {RUB, 2}, {EUR, 2}, {CNY, 2}, {GBP, 2}, {JPY, 0}}
}

// Denominations returns a fresh, stable list for input and presentation.
// It is not a list of currencies enabled for invoices.
func Denominations() []Denomination {
	all := denominationTable()
	return all[:]
}

func LookupDenomination(code Currency) (Denomination, bool) {
	for _, d := range denominationTable() {
		if d.Currency == code {
			return d, true
		}
	}
	return Denomination{}, false
}

// ParseCurrencyAmount is denomination-only. It accepts strictly positive ASCII
// decimal text with at most 29 integral digits and the currency's exact scale.
// It never rounds user input or infers a payment method.
func ParseCurrencyAmount(code Currency, value string) (Amount, error) {
	d, ok := LookupDenomination(code)
	if !ok {
		return Amount{}, ErrUnsupportedCurrency
	}
	places := int(d.MinorUnits)
	n, frac, ok := positiveDecimal(value, maxFiatIntDigits, places, maxFiatIntDigits+places)
	if !ok {
		return Amount{}, ErrInvalidAmount
	}
	n.Mul(n, pow10(places-frac))
	return Amount{currency: code, minor: n.String()}, nil
}

func formatMinor(s string, places int) string {
	if s == "" || places == 0 {
		return s
	}
	if len(s) <= places {
		s = strings.Repeat("0", places+1-len(s)) + s
	}
	i := len(s) - places
	return s[:i] + "." + s[i:]
}
