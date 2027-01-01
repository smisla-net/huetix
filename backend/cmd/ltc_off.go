//go:build !linux || !huetix_ltc_stock_regtest_fixture

package cmd

import (
	"context"
	"database/sql"
	"github.com/smisla-net/huetix/backend/gateway"
)

// The stock binary neither reads a fixture selector nor opens a node.
func configureLitecoinLab(context.Context, *sql.DB, *gateway.FixedFiatRuntimeHTTPAdmission, *gateway.HTTPConfig, string) {
}
