package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/smisla-net/huetix/backend"
	"github.com/smisla-net/huetix/backend/runtimecfg"
	"github.com/urfave/cli/v3"
)

func newVersionCommand() *cli.Command {
	return &cli.Command{
		Name:  "version",
		Usage: "Show the Huetix version or build identity",
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "build-sha",
				Usage: "Print the full source commit SHA; refuse unknown or dirty builds",
			},
		},
		Action: func(_ context.Context, c *cli.Command) error {
			out := c.Root().Writer
			if c.Bool("build-sha") {
				return writeVersionBuildSHA(out, runtimecfg.BuildID())
			}
			_, err := fmt.Fprintln(out, "Huetix version:", backend.Version)
			return err
		},
	}
}

func writeVersionBuildSHA(out io.Writer, id string) error {
	if !cleanBuildSHA(id) {
		return errors.New("build SHA unavailable; rebuild from a clean, pinned checkout")
	}
	_, err := fmt.Fprintln(out, id)
	return err
}

func cleanBuildSHA(id string) bool {
	if len(id) != 40 || id == "0000000000000000000000000000000000000000" {
		return false
	}
	for i := range len(id) {
		b := id[i]
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
			return false
		}
	}
	return true
}
