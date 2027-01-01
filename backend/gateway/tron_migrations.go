package gateway

import (
	_ "embed"

	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/tronscan"
)

//go:embed tron_orders_schema.sql
var tronOrdersSchema string

//go:embed tron_effect_schema.sql
var tronEffectSchema string

// ExtendedRuntimeMigrations preserves exactly the old release sequences.
// TRON is step 13 of the full currently deployed BSC/TON profile; disabling
// issuance does not remove this schema selection.
func ExtendedRuntimeMigrations(usdc, bnb, tronEnabled bool) []database.Step {
	steps := RuntimeMigrations(usdc, bnb)
	if !tronEnabled {
		return steps
	}
	if !bnb || len(steps) != 12 {
		return nil
	}
	return append(steps, database.Step{Name: "tron-pilot", DDL: tronOrdersSchema + tronscan.SchemaSQL + tronEffectSchema,
		Grants: tronscan.GrantsSQL + `
GRANT SELECT,INSERT ON huetix_m0.tron_recipients TO {{runtime}};
GRANT UPDATE(current_tron_recipient,tron_callback_version) ON huetix_m0.projects TO {{runtime}};
GRANT SELECT,INSERT,DELETE ON huetix_m0.tron_amount_reservations TO {{runtime}};
GRANT SELECT,INSERT ON huetix_m0.tron_dispositions TO {{runtime}};
`})
}
