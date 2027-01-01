// Use this command only with a trusted server-side project SDK configuration.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"time"

	"github.com/smisla-net/huetix/sdk/go"
)

type v2Client interface {
	CreateOrder(context.Context, merchant.ManualFiatCreateInput) (merchant.ManualFiatOrder, error)
	GetOrder(context.Context, string) (merchant.ManualFiatOrder, error)
}

type stopCode string

func (s stopCode) Error() string { return string(s) }

var exactSavedTrade = regexp.MustCompile("^[A-Za-z0-9]{18}$")

func expected(order merchant.ManualFiatOrder, ref string) bool {
	return order.ExternalOrderID == ref && order.TradeType == "usdt.bep20" &&
		order.CallbackProfile == merchant.ManualPaidV3Profile
}

// Compare every term in the typed response, not only the ID or amount. HTTP
// creation metadata and the current status are checked separately.
func sameTerms(a, b merchant.ManualFiatOrder) bool {
	a.Created, b.Created = nil, nil
	a.Status, b.Status = "", ""
	return a == b
}

func smoke(ctx context.Context, c v2Client, mode string, in merchant.ManualFiatCreateInput, savedTrade string) (merchant.ManualFiatOrder, error) {
	var zero merchant.ManualFiatOrder
	if mode == "read" {
		if !exactSavedTrade.MatchString(savedTrade) {
			return zero, stopCode("SAVED_ORDER_ID_REQUIRED")
		}
		saved, err := c.GetOrder(ctx, in.ExternalOrderID)
		if err != nil {
			return zero, err
		}
		if !expected(saved, in.ExternalOrderID) || saved.Created != nil || saved.TradeID != savedTrade {
			return zero, stopCode("READBACK_MISMATCH")
		}
		return saved, nil
	}
	if mode != "check" {
		return zero, stopCode("USAGE")
	}
	opened, err := c.CreateOrder(ctx, in)
	if err != nil {
		return zero, err
	}
	if !expected(opened, in.ExternalOrderID) || opened.Created == nil || !*opened.Created {
		return zero, stopCode("REFERENCE_NOT_FRESH")
	}
	saved, err := c.GetOrder(ctx, in.ExternalOrderID)
	if err != nil {
		return zero, err
	}
	if saved.Created != nil || !sameTerms(saved, opened) {
		return zero, stopCode("READBACK_MISMATCH")
	}
	// This is a deliberate same-intent replay, not a retry after a failure.
	replayed, err := c.CreateOrder(ctx, in)
	if err != nil {
		return zero, err
	}
	if replayed.Created == nil || *replayed.Created || !sameTerms(replayed, opened) ||
		(saved.Status == merchant.ManualFiatPaid && replayed.Status != merchant.ManualFiatPaid) {
		return zero, stopCode("REPLAY_MISMATCH")
	}
	return replayed, nil
}

type loadSmokeClients func(origin, token string) (func(context.Context, string) error, v2Client, error)

func openSmokeClients(origin, token string) (func(context.Context, string) error, v2Client, error) {
	probe, err := merchant.NewClient(origin, token)
	if err != nil {
		return nil, nil, err
	}
	client, err := merchant.NewManualFiatClient(origin, token)
	if err != nil {
		return nil, nil, err
	}
	return probe.ConfirmProject, client, nil
}

func run(args []string, get func(string) string, out, errOut io.Writer) int {
	return runWithClients(args, get, out, errOut, openSmokeClients)
}

func runWithClients(args []string, get func(string) string, out, errOut io.Writer, load loadSmokeClients) int {
	read := len(args) == 1 && args[0] == "read"
	check := len(args) == 3 && args[0] == "check"
	if (!read && !check) || (check && get("HUETIX_SDK_SMOKE_CREATE") != "isolated-test-only") {
		fmt.Fprintln(errOut, "Use read, or explicitly enable check FIAT MONEY on an isolated test project.")
		return 2
	}
	in := merchant.ManualFiatCreateInput{ExternalOrderID: get("HUETIX_TEST_ORDER_REF")}
	origin, token := get("HUETIX_CHECKOUT_ORIGIN"), get("HUETIX_ORDER_TOKEN")
	project := get("HUETIX_EXPECTED_PROJECT")
	if in.ExternalOrderID == "" || origin == "" || token == "" || project == "" {
		fmt.Fprintln(errOut, "Configure the trusted HTTPS origin, project token, HUETIX_EXPECTED_PROJECT and test reference.")
		return 2
	}
	savedTrade := ""
	if read {
		savedTrade = get("HUETIX_TEST_TRADE_ID")
		if !exactSavedTrade.MatchString(savedTrade) {
			fmt.Fprintln(errOut, "SAVED_ORDER_ID_REQUIRED: configure the trusted HUETIX_TEST_TRADE_ID. No request was made.")
			return 2
		}
	}
	if check {
		in.Fiat, in.Money = args[1], args[2]
	}
	confirm, client, err := load(origin, token)
	if err != nil {
		fmt.Fprintln(errOut, "Invalid SDK configuration.")
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// The same trusted origin and bearer configure both clients. This GET
	// confirms the project, not issuance readiness or a webhook key.
	if err := confirm(ctx, project); err != nil {
		fmt.Fprintln(errOut, "PROJECT_NOT_CONFIRMED: check the configured project and read permission; no MANUAL request sent.")
		return 1
	}
	result, err := smoke(ctx, client, args[0], in, savedTrade)
	if err != nil {
		code := stopCode("CHECK_INCONCLUSIVE")
		if s, ok := err.(stopCode); ok {
			code = s
		}
		if read {
			fmt.Fprintln(errOut, string(code)+": reconcile the original saved invoice; no status or link was confirmed.")
		} else {
			fmt.Fprintln(errOut, string(code)+": keep the same reference and intent; do not create a replacement.")
		}
		return 1
	}
	status := struct {
		Status        merchant.ManualFiatStatus `json:"status"`
		Currency      string                    `json:"currency"`
		ReplayChecked bool                      `json:"replay_checked"`
	}{result.Status, result.Original.Currency, check}
	if err := json.NewEncoder(out).Encode(status); err != nil {
		fmt.Fprintln(errOut, "Cannot write the check result; keep the same reference.")
		return 1
	}
	return 0
}

func main() { os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr)) }
