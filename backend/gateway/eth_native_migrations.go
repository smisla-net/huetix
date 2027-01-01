package gateway

import (
	_ "embed"

	"github.com/smisla-net/huetix/backend/gateway/database"
)

//go:embed eth_native_schema.sql
var ethNativeSchema string

// EthereumNativeRuntimeMigrations preserves the full previous profile exactly.
func EthereumNativeRuntimeMigrations(usdc, bnb, tron, eth, ethUSDC, native bool) []database.Step {
	steps := EthereumUSDCRuntimeMigrations(usdc, bnb, tron, eth, ethUSDC)
	if !native {
		return steps
	}
	if !ethUSDC || len(steps) != 15 {
		return nil
	}
	return append(steps, database.Step{Name: "ethereum-native-plain", DDL: ethNativeSchema, Grants: `
GRANT SELECT,INSERT ON huetix_m0.eth_native_inbox,huetix_m0.eth_native_dispositions TO {{runtime}};
`})
}
