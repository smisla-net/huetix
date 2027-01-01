package main

import (
	"context"
	"fmt"
	"os"

	"github.com/smisla-net/huetix/backend/cmd"
)

func main() {
	if err := cmd.Gateway().Run(context.Background(), os.Args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
