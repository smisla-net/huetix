package orderstore

import (
	"context"
	"database/sql"
	"errors"

	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/tronrail"
)

// lockedRailUSDIdentity reads only identity metadata in the method-bearing
// catalog. It must run after the project lock and transaction authorization.
// The caller may project USD values only for the exact approved row returned
// here, never to discover whether a shared reference is already occupied.
func lockedRailUSDIdentity(ctx context.Context, tx *sql.Tx, project, external, method, policy string) (string, error) {
	var trade, savedMethod, savedPolicy string
	var hasUSD, isBSCUSDT bool
	err := tx.QueryRowContext(ctx, lockedRailUSDIdentitySQL, project, external).
		Scan(&trade, &savedMethod, &savedPolicy, &hasUSD, &isBSCUSDT)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrMissing
	}
	if err != nil || !canonicalRailTradeID(trade) {
		return "", ErrUnavailable
	}
	if savedPolicy == fixedFiatBSCOrderPolicy {
		if hasUSD || savedMethod != "usdt.bep20" || !isBSCUSDT {
			return "", ErrUnavailable
		}
		return "", ErrIntentConflict
	}
	if !hasUSD || (savedMethod == "usdt.bep20") != isBSCUSDT || !admittedRailUSDPolicy(savedMethod, savedPolicy) {
		return "", ErrUnavailable
	}
	if savedMethod != method {
		return "", ErrIntentConflict
	}
	if savedPolicy != policy {
		return "", ErrUnavailable
	}
	return trade, nil
}

// Match the ordinary checkout wire's 18-character ASCII trade ID.
func canonicalRailTradeID(id string) bool {
	if len(id) != 18 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
			return false
		}
	}
	return true
}

// Read-side identity policy only, not an allocator or settlement policy.
// USDC and BNB stores import this package, so their distinct amount policy
// literals mirror the current catalog here without a reverse import.
func admittedRailUSDPolicy(method, policy string) bool {
	switch method {
	case "usdt.bep20":
		// Original explicitly imported whole-second invoices remain obligations.
		// See settlement.LegacyPolicy and the stock historical-policy test.
		return policy == AmountPolicy || policy == "legacy-half-up18"
	case "usdc.bep20":
		return policy == "m0-usdc-cent-allocation-v1"
	case "bsc.bnb":
		return policy == "bsc-bnb-rounded-up-reserve-v1"
	case TONNativeMethod, TONUSDTMethod:
		return policy == TONAmountPolicy
	case tronrail.USDT, tronrail.TRX:
		return policy == TRONAmountPolicy
	default:
		token, ok := ethrail.Lookup(method)
		return ok && method == token.Method && policy == token.AmountPolicy()
	}
}

const lockedRailUSDIdentitySQL = `SELECT trade_id,method,amount_policy,price_usd IS NOT NULL,(` + legacyBSCOrderPredicate + `) IS TRUE
 FROM huetix_m0.orders WHERE project_id=$1 AND external_order_id=$2`
