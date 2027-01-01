package main

import (
	"fmt"
	"os"

	"github.com/smisla-net/huetix/backend/gateway/audience"
)

func main() {
	if audience.Run(os.Args[1:], os.Stdin, os.Stdout) != nil {
		fmt.Fprintln(os.Stderr, "checkout-audience: operation refused. Usage: checkout-audience country|device|both|status|record|prune|off /private/directory project_id")
		os.Exit(1)
	}
}
