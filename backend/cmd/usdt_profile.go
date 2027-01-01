package cmd

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"time"

	"github.com/smisla-net/huetix/backend/gateway"
)

const (
	limitedUSDTFlag  = "usdt-bsc-ton"
	buyerCheckoutEnv = "HUETIX_M0_WEB_BUYER_CHECKOUT"
	usdtBSCFile      = "/run/huetix-usdt/bsc-rpc"
	installedTONFile = "/run/huetix-usdt/ton.json"
)

var errLimitedUSDT = errors.New("first-owner USDT profile refused")

func installedSourceFile(path string) bool {
	s, err := os.Lstat(path)
	return err == nil && s.Mode() == 0400 && s.Size() > 0 && s.Size() <= 8192
}

func limitedUSDTRPC() (gateway.RPCConfig, error) {
	return gateway.ReadPrimaryHTTPSRPCFile(usdtBSCFile)
}

// Only the existing USDT discovery and issuance switch is selected. Do not
// mutate process-wide configuration or implicitly enable native TON issuance.
func limitedUSDTConfig(name string) string {
	switch name {
	case "HUETIX_M0_TON_SOURCE_FILE":
		return installedTONFile
	case "HUETIX_M0_TON_USDT_ISSUANCE":
		return "1"
	}
	return ""
}

// Only fixed public diagnostics leave this command. Never print a parser
// error, a path, an identifier or any provider configuration.
func checkLimitedUSDTSources(bsc, ton string, out io.Writer) error {
	if _, err := gateway.ReadPrimaryHTTPSRPCFile(bsc); err != nil {
		io.WriteString(out, "HOLD_FIRST_OWNER_USDT_BSC\n")
		return errLimitedUSDT
	}
	if installedSourceFile(ton) {
		if source, err := gateway.LoadTONSource(ton); err == nil && source != nil {
			source.Close()
			return nil
		}
	}
	io.WriteString(out, "HOLD_FIRST_OWNER_USDT_TON\n")
	return errLimitedUSDT
}

// Activation only, never a restart condition. All writers must stay stopped
// from the check through replacement. No rows, credentials or balances leave
// PostgreSQL. The current addresses have project-scoped foreign keys.
const limitedUSDTActivationSQL = `SELECT
 NOT EXISTS(SELECT FROM pg_catalog.pg_stat_activity WHERE datname=pg_catalog.current_database() AND pid<>pg_catalog.pg_backend_pid())
 AND NOT EXISTS(SELECT FROM huetix_m0.orders)
 AND NOT EXISTS(SELECT FROM huetix_m0.amount_reservations)
 AND NOT EXISTS(SELECT FROM huetix_m0.inbox)
 AND NOT EXISTS(SELECT FROM huetix_m0.ton_inbox)
 AND NOT EXISTS(SELECT FROM huetix_m0.payment_effects)
 AND NOT EXISTS(SELECT FROM huetix_m0.callback_outbox)
 AND NOT EXISTS(SELECT FROM huetix_m0.callback_delivery),
 EXISTS(SELECT FROM huetix_m0.projects p
   JOIN huetix_m0.callback_versions v ON (v.project_id,v.version)=(p.id,p.callback_version)
   WHERE p.owner_username=$1 AND p.current_address IS NOT NULL AND p.current_ton_owner_raw IS NOT NULL
     AND v.ton_profile='epusdt-ton-memo-v1'
     AND EXISTS(SELECT FROM huetix_m0.merchant_credentials k
                WHERE k.project_id=p.id AND k.can_create AND k.revoked_at IS NULL))`

func checkLimitedUSDTActivation(parent context.Context, db *sql.DB, owner string, out io.Writer) error {
	if err := checkLimitedUSDTSources(usdtBSCFile, installedTONFile, out); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return errLimitedUSDT
	}
	defer tx.Rollback()
	var unused, configured bool
	if tx.QueryRowContext(ctx, limitedUSDTActivationSQL, owner).Scan(&unused, &configured) != nil || !unused {
		io.WriteString(out, "HOLD_FIRST_OWNER_USDT_DATABASE\n")
		return errLimitedUSDT
	}
	if !configured {
		io.WriteString(out, "HOLD_FIRST_OWNER_USDT_PROJECT\n")
		return errLimitedUSDT
	}
	if err := tx.Commit(); err != nil {
		return errLimitedUSDT
	}
	_, err = io.WriteString(out, "PASS_FIRST_OWNER_USDT_CHECKED\n")
	return err
}
