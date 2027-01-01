package gateway

import (
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

// Migrations are executed by a different login before starting the application.
func Migrations() []database.Step {
	return []database.Step{
		{Name: "projects", DDL: owner.SchemaSQL, Grants: `
			GRANT SELECT,INSERT ON huetix_m0.projects,huetix_m0.recipients,
				huetix_m0.callback_versions,huetix_m0.merchant_credentials TO {{runtime}};
			GRANT UPDATE(current_address,callback_version) ON huetix_m0.projects TO {{runtime}};
			GRANT UPDATE(start_height) ON huetix_m0.recipients TO {{runtime}};
			GRANT UPDATE(revoked_at) ON huetix_m0.merchant_credentials TO {{runtime}};`},
		{Name: "orders", DDL: orderstore.SchemaSQL, Grants: `
			GRANT SELECT,INSERT,UPDATE(status) ON huetix_m0.orders TO {{runtime}};
			GRANT SELECT,INSERT,DELETE ON huetix_m0.amount_reservations TO {{runtime}};`},
		{Name: "scanner", DDL: scanner.SchemaSQL, Grants: `
			GRANT SELECT,INSERT ON huetix_m0.scan_cursors,huetix_m0.scan_incidents,huetix_m0.inbox TO {{runtime}};
			GRANT UPDATE(height,block_hash,incident,checked,gap_from,gap_to,last_error) ON huetix_m0.scan_cursors TO {{runtime}};
			GRANT UPDATE(incident,state) ON huetix_m0.inbox TO {{runtime}};`},
		{Name: "settlement", DDL: settlement.SchemaSQL, Grants: `
			GRANT SELECT,INSERT ON huetix_m0.payment_effects,huetix_m0.callback_outbox,huetix_m0.settlement_results TO {{runtime}};`},
		{Name: "delivery", DDL: delivery.SchemaSQL, Grants: `
			GRANT SELECT,INSERT ON huetix_m0.callback_delivery TO {{runtime}};
			GRANT UPDATE(state,attempts,due_at,lease_token,lease_until,last_error,delivered_at)
				ON huetix_m0.callback_delivery TO {{runtime}};`},
		{Name: "ton-native", DDL: tonSchema, Grants: tonGrants},
		{Name: "ton-usdt", DDL: tonUSDTSchema, Grants: tonUSDTGrants},
	}
}
