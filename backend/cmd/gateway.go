package cmd

import (
	"context"
	"os"

	"github.com/smisla-net/huetix/backend"
	"github.com/urfave/cli/v3"
)

// Gateway exposes only the commands used by the container entrypoint.
// Configuration comes from the service environment and the mounted volumes.
func Gateway() *cli.Command {
	return &cli.Command{
		Name: "huetix", Usage: "Huetix payment gateway", Version: backend.Version,
		Commands: []*cli.Command{
			{
				Name: "start", Usage: "Serve the payment gateway",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name: "postgres", Usage: "Runtime PostgreSQL connection string",
						Sources: cli.EnvVars("POSTGRESQL_DSN"),
					},
					&cli.StringFlag{
						Name: "listen", Usage: "HTTP listen address", Value: ":8080",
						Sources: cli.EnvVars("LISTEN"),
					},
					&cli.BoolFlag{Name: configuredNetworksFlag, OnlyOnce: true, Usage: "Enable configured payment networks"},
				},
				Action: func(ctx context.Context, c *cli.Command) error {
					if !configuredNetworksSupported || !c.Bool(configuredNetworksFlag) ||
						os.Getenv("HUETIX_DEPLOYMENT_MODE") != "networks" || !installSelected() {
						return errConfiguredNetworks
					}
					return runGateway(ctx, c)
				},
			},
			{
				Name: "migrate", Usage: "Prepare or verify the database",
				Flags: []cli.Flag{
					&cli.BoolFlag{Name: installProbe, OnlyOnce: true, Usage: "Check an empty database"},
					&cli.BoolFlag{Name: installFresh, OnlyOnce: true, Usage: "Install on an empty database"},
					&cli.BoolFlag{Name: installVerify, OnlyOnce: true, Usage: "Verify an installed database"},
				},
				Action: func(ctx context.Context, c *cli.Command) error {
					if os.Getenv("HUETIX_DEPLOYMENT_MODE") != "networks" || c.Args().Len() != 0 || !installSelected() {
						return errInstallation
					}
					var selected string
					for _, name := range []string{installProbe, installFresh, installVerify} {
						if c.IsSet(name) {
							if !c.Bool(name) || selected != "" {
								return errInstallation
							}
							selected = name
						}
					}
					if selected == "" {
						return errInstallation
					}
					return firstInstallation(ctx, selected)
				},
			},
			newOwnerRecoveryCommand(), newVersionCommand(),
		},
	}
}
