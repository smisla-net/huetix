package gateway

import (
	_ "embed"

	"github.com/smisla-net/huetix/backend/gateway/database"
)

//go:embed eth_usdc_schema.sql
var ethUSDCSchema string

// EthereumUSDCRuntimeMigrations adds USDC schema but does not enable issuance.
func EthereumUSDCRuntimeMigrations(usdc, bnb, tron, eth, ethUSDC bool) []database.Step {
	steps := EthereumRuntimeMigrations(usdc, bnb, tron, eth)
	if !ethUSDC {
		return steps
	}
	if !eth || len(steps) != 14 {
		return nil
	}
	return append(steps, database.Step{Name: "ethereum-token-usdc", DDL: ethUSDCSchema})
}
