package gateway

import (
	_ "embed"

	"github.com/smisla-net/huetix/backend/gateway/database"
)

//go:embed eth_delegated_schema.sql
var ethDelegatedSchema string

// EthereumDelegatedRuntimeMigrations appends the schema of the inactive
// delegated lane; merely installing this step never enables issuance or workers.
func EthereumDelegatedRuntimeMigrations(usdc, bnb, tron, eth, ethUSDC, native, delegated bool) []database.Step {
	steps := EthereumNativeRuntimeMigrations(usdc, bnb, tron, eth, ethUSDC, native)
	if !delegated {
		return steps
	}
	if !native || len(steps) != 16 {
		return nil
	}
	return append(steps, database.Step{Name: "ethereum-native-delegated", DDL: ethDelegatedSchema, Grants: `
GRANT SELECT,INSERT ON huetix_m0.eth_delegated_enrollment,huetix_m0.eth_delegated_watch,huetix_m0.eth_delegated_order,
 huetix_m0.eth_delegated_fact,huetix_m0.eth_delegated_job,huetix_m0.eth_delegated_positive,huetix_m0.eth_delegated_disposition TO {{runtime}};
GRANT UPDATE(cursor_height,cursor_hash,cursor_time,attempted_at,checked_at,held) ON huetix_m0.eth_delegated_watch TO {{runtime}};
GRANT UPDATE(state,due_at,attempts,lease_epoch,lease_until,last_error) ON huetix_m0.eth_delegated_job TO {{runtime}};
`})
}
