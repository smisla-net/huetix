package gateway

import (
	_ "embed"

	"github.com/smisla-net/huetix/backend/gateway/database"
)

//go:embed fixed_fiat_manual_issue_schema.sql
var fixedFiatManualIssueSchema string

// FixedFiatManualIssueMigration describes an unregistered successor to the
// exact fixed-fiat read/drain profile. It grants no application role access,
// does not select an active rule, and does not alter ordinary issuance.
// The ordered predecessor, privileged rule publication and optional exact
// EXECUTE admission must be reviewed and composed separately.
func FixedFiatManualIssueMigration() database.Step {
	return database.Step{
		Name: "fixed-fiat-manual-rub-issuer-v1",
		DDL:  fixedFiatManualIssueSchema,
	}
}
