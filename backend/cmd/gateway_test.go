package cmd

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"testing"

	"github.com/urfave/cli/v3"
)

func TestGatewayCommands(t *testing.T) {
	t.Setenv("HUETIX_DEPLOYMENT_MODE", "networks")
	var names []string
	for _, c := range Gateway().Commands {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, []string{"start", "migrate", "owner-recovery-token", "version"}) {
		t.Fatalf("unexpected gateway commands %q", names)
	}
	for _, args := range [][]string{
		{"start"}, {"start", "--sqlite", "unused"}, {"start", "--usdt-bsc-ton=serve"},
		{"start", "--networks=false"}, {"migrate"},
		{"migrate", "--fresh-offline"},
		{"migrate", "--fresh", "--verify"},
		{"migrate", "--check-empty=false"},
	} {
		app := Gateway()
		app.Writer, app.ErrWriter = io.Discard, io.Discard
		if err := app.Run(context.Background(), append([]string{"huetix"}, args...)); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestProductVersionAndDatabaseCommands(t *testing.T) {
	app := Gateway()
	if app.Version != "0.0.1" {
		t.Fatalf("unexpected product version %q", app.Version)
	}
	var flags []string
	for _, flag := range app.Commands[1].Flags {
		flags = append(flags, flag.Names()...)
	}
	if !slices.Equal(flags, []string{"check-empty", "fresh", "verify"}) {
		t.Fatalf("unexpected database arguments %v", flags)
	}
}

func TestContainerMigrationRejectsInvalidInputs(t *testing.T) {
	t.Setenv("HUETIX_DEPLOYMENT_MODE", "networks")
	t.Setenv(installOID, "not-an-oid")
	t.Setenv(installBuild, "invalid")
	for _, name := range []string{"POSTGRESQL_MIGRATION_DSN", "POSTGRESQL_DSN"} {
		t.Setenv(name, "postgresql://synthetic:%ZZ-probe-marker@fixture.invalid/db")
	}
	for _, mode := range []string{"check-empty", "fresh", "verify"} {
		t.Run(mode, func(t *testing.T) {
			app := Gateway()
			app.Writer, app.ErrWriter = io.Discard, io.Discard
			err := app.Run(t.Context(), []string{"huetix", "migrate", "--" + mode})
			if !errors.Is(err, errInstallation) || err.Error() != errInstallation.Error() {
				t.Fatal("expected a fixed pre-connection refusal")
			}
		})
	}
}

func TestGatewayInstancesHaveIndependentCommandsAndFlags(t *testing.T) {
	left, right := Gateway(), Gateway()
	for i, command := range left.Commands {
		other := right.Commands[i]
		if command == other {
			t.Errorf("shared command %s", command.Name)
		}
		for j, flag := range command.Flags {
			if flag == other.Flags[j] {
				t.Errorf("shared command flag %s %v", command.Name, flag.Names())
			}
		}
	}
}

func TestGatewayStartOptions(t *testing.T) {
	for _, name := range []string{"POSTGRESQL_DSN", "LISTEN"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("POSTGRESQL_MIGRATION_DSN", "synthetic-migration")
	t.Setenv("POSTGRESQL_ADMIN_DSN", "synthetic-admin")

	check := func(args []string, postgres, listen string, networks bool) {
		t.Helper()
		app := Gateway()
		app.Writer, app.ErrWriter = io.Discard, io.Discard
		// Capture parsed inputs at the real start boundary without opening a DB.
		app.Command("start").Action = func(_ context.Context, c *cli.Command) error {
			if c.String("postgres") != postgres || c.String("listen") != listen ||
				c.Bool(configuredNetworksFlag) != networks {
				t.Error("unexpected runtime DSN, listen address, or network selection")
			}
			return nil
		}
		if err := app.Run(t.Context(), append([]string{"huetix", "start"}, args...)); err != nil {
			t.Fatal(err)
		}
	}
	check(nil, "", ":8080", false)
	t.Setenv("POSTGRESQL_DSN", "synthetic-runtime")
	t.Setenv("LISTEN", ":8000")
	check([]string{"--networks", "--postgres=explicit", "--listen=:9000"}, "explicit", ":9000", true)
	check(nil, "synthetic-runtime", ":8000", false)
	check([]string{"--postgres=", "--listen="}, "", "", false)
}
