package orderhttp

import (
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/shopspring/decimal"
)

// The guest app inserts a newly issued invoice before its next list refresh.
// Include the cached display rate even when there is no previous invoice.
func (d *guestAPI) displayUSDTRate() string {
	if d.usdPerUSDT == nil {
		return ""
	}
	return displayUSDTRate(d.usdPerUSDT(), time.Now())
}

func displayUSDTRate(price owner.MarketRate, now time.Time) string {
	if price.Source == "" || price.Observed.After(now.Add(30*time.Second)) || now.Sub(price.Observed) > 5*time.Minute {
		return ""
	}
	if len(price.Rate) > 64 || strings.ContainsAny(price.Rate, "eE") {
		return ""
	}
	rate, err := decimal.NewFromString(price.Rate)
	if err != nil || !rate.IsPositive() {
		return ""
	}
	// An optional estimate must fit the wallet's decimal format. Never round
	// the reference price to make it fit or reject the rest of the wallet.
	value := rate.String()
	whole, fraction, _ := strings.Cut(value, ".")
	if len(whole) > 36 || len(fraction) > 18 {
		return ""
	}
	return value
}
