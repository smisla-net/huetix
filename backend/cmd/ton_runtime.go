package cmd

import (
	"context"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/tonworker"
)

// configureGatewayTON affects only TON provider admission. Pending settlement
// and callback delivery remain independently managed by the existing runtime.
func configureGatewayTON(workers *gateway.Workers, get func(string) string, report func(string)) {
	var scope *tonworker.SharedRetryScope
	switch get("HUETIX_M0_TON_SHARED_RETRY") {
	case "", "0":
		// Stock constructor: do not read pins or the optional store.
	case "1":
		pins, err := gatewayTONRetryPins(get)
		if err != nil {
			workers.NoteTONSourceConfigurationRefused()
			report("optional TON shared Retry-After configuration refused")
			return
		}
		scope = &tonworker.SharedRetryScope{Database: pins.Database, DatabaseOID: pins.DatabaseOID,
			RuntimeRole: pins.RuntimeRole, Anchor: pins.Anchor, Budget: pins.Budget}
	default:
		workers.NoteTONSourceConfigurationRefused()
		report("optional TON shared Retry-After configuration refused")
		return
	}
	src, err := gateway.LoadTONSource(get("HUETIX_M0_TON_SOURCE_FILE"))
	if err != nil {
		workers.NoteTONSourceConfigurationRefused()
		report("optional TON source configuration refused")
		return
	}
	if src == nil {
		if scope != nil {
			workers.NoteTONSourceConfigurationRefused()
			report("optional TON shared Retry-After requires a configured source")
		}
		return
	}
	var quote func(context.Context) (orderstore.TONQuote, error)
	if get("HUETIX_M0_TON_NATIVE_ISSUANCE") == "1" {
		quote = gateway.CurrentTONNativeQuote
	}
	if scope == nil {
		err = workers.ConfigureTON(src, quote)
	} else {
		err = workers.ConfigureTONSharedRetry(src, quote, *scope)
	}
	if err != nil {
		src.Close()
		workers.NoteTONSourceConfigurationRefused()
		report("optional TON source initialization unavailable")
		return
	}
	if get("HUETIX_M0_TON_USDT_ISSUANCE") == "1" {
		if err := workers.ConfigureTONUSDT(gateway.CurrentTONUSDTQuote); err != nil {
			report("optional TON USDT issuance unavailable")
		}
	}
}
