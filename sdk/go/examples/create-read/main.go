package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"time"

	"github.com/smisla-net/huetix/sdk/go"
)

var savedTradeID = regexp.MustCompile(`^[A-Za-z0-9]{18}$`)

func main() {
	if len(os.Args) != 3 || !savedTradeID.MatchString(os.Args[2]) {
		fmt.Fprintln(os.Stderr, "Read-only: set HUETIX_CHECKOUT_ORIGIN, HUETIX_ORDER_TOKEN and HUETIX_EXPECTED_PROJECT; pass a saved shop order ID and the expected 18-character Huetix trade ID. No price or Create.")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		var e *merchant.Error
		if errors.As(err, &e) {
			fmt.Fprintln(os.Stderr, e.Error())
		} else {
			fmt.Fprintln(os.Stderr, "Invalid SDK configuration or order input.")
		}
		os.Exit(1)
	}
}

func run(ref, expectedTrade string) error {
	if !savedTradeID.MatchString(expectedTrade) {
		return errors.New("expected saved trade ID missing")
	}
	c, err := merchant.NewClient(os.Getenv("HUETIX_CHECKOUT_ORIGIN"), os.Getenv("HUETIX_ORDER_TOKEN"))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := c.ConfirmProject(ctx, os.Getenv("HUETIX_EXPECTED_PROJECT")); err != nil {
		return err
	}
	o, err := c.GetOrder(ctx, ref)
	if err != nil {
		return err
	}
	if o.TradeID != expectedTrade {
		return errors.New("order readback differs from saved trade ID")
	}
	fmt.Println("Saved invoice status:", o.Status)
	return nil
}
