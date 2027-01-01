package gateway

import (
	_ "embed"
	"github.com/smisla-net/huetix/backend/gateway/database"
)

//go:embed eth_pilot_schema.sql
var ethPilotSchema string

// EthereumRuntimeMigrations only appends to the complete thirteen-step schema.
// Schema selection and payment issuance are deliberately independent.
func EthereumRuntimeMigrations(usdc, bnb, tron, eth bool) []database.Step {
	steps := ExtendedRuntimeMigrations(usdc, bnb, tron)
	if !eth {
		return steps
	}
	if !tron || len(steps) != 13 {
		return nil
	}
	return append(steps, database.Step{Name: "ethereum-token-pilot", DDL: ethPilotSchema, Grants: `
GRANT SELECT,INSERT ON huetix_m0.evm_address_owners,huetix_m0.eth_recipients,huetix_m0.eth_inbox,huetix_m0.eth_dispositions TO {{runtime}};
GRANT SELECT,INSERT,UPDATE ON huetix_m0.eth_scan_watch TO {{runtime}};
GRANT UPDATE(current_eth_recipient,eth_callback_version) ON huetix_m0.projects TO {{runtime}};
GRANT SELECT,INSERT,DELETE ON huetix_m0.eth_amount_reservations TO {{runtime}};
`})
}
