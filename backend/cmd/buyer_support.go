package cmd

import "github.com/smisla-net/huetix/backend/gateway"

const ordinaryBuyerUISupportEnv = "HUETIX_M0_WEB_BUYER_WITH_CHECKOUT_SUPPORT"

// The caller supplies only the exact checked serving profile (including
// releaseSchema's stock ledger/catalog pin) and the already admitted support
// installation. This is not a first-owner selector, rail or issuance flag.
func ordinaryBuyerUISupportRequested(firstOwner bool, flag string, schema uint32, profile gateway.FixedFiatRuntimeProfile,
	writer, supportAdmitted bool) bool {
	return !firstOwner && flag == "1" && schema == 22 &&
		profile == gateway.FixedFiatRuntimeManualCommon && !writer && supportAdmitted
}
