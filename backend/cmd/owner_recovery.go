package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/urfave/cli/v3"
)

func newOwnerRecoveryCommand() *cli.Command {
	return &cli.Command{
		Name:  "owner-recovery-token",
		Usage: "Print a ten-minute owner setup or recovery code from the local Huetix gateway",
		Action: func(ctx context.Context, c *cli.Command) error {
			if c.NArg() != 0 || os.Getenv("HUETIX_DEPLOYMENT_MODE") != "networks" {
				return errors.New("run huetix-recovery in the gateway container")
			}
			dsn := os.Getenv("POSTGRESQL_DSN")
			if err := validateInstallationInputs(dsn, os.Getenv(installBuild), false, false); err != nil {
				return errors.New("owner recovery requires the verified Huetix installation")
			}
			key, err := os.ReadFile("/run/huetix-networks/bsc-key")
			if err != nil || len(key) != 32 {
				return errors.New("owner installation key is unavailable")
			}
			config, err := pgx.ParseConfig(dsn)
			if err != nil {
				return errors.New("owner installation database unavailable")
			}
			config.ValidateConnect = installTarget("huetix_runtime", os.Getenv(installOID), true)
			db := stdlib.OpenDB(*config)
			defer db.Close()
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			code, err := owner.IssueOwnerRecoveryCode(ctx, db, key, os.Getenv("HUETIX_M0_OWNER_ORIGIN"), os.Getenv("HUETIX_M0_OWNER_USERNAME"))
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(c.Root().Writer, code)
			return err
		},
	}
}
