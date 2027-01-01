package tron

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const balanceFixtureHex = "410000000000000000000000000000000000000001"

func TestTRONAccountBalanceSharesFinancialGateAndQuota(t *testing.T) {
	const key = "synthetic-account-key"
	c, err := newClient(key, 0)
	if err != nil {
		t.Fatal(err)
	}
	a, err := ParseAddress(balanceFixtureHex)
	if err != nil {
		t.Fatal(err)
	}
	status, starts, durable := http.StatusOK, 0, 0
	c.balanceHTTP.Transport = pacingRoundTrip(func(req *http.Request) (*http.Response, error) {
		starts++
		if req.Method != http.MethodGet || req.URL.String() != tronGridOrigin+"/v1/accounts/"+a.Base58+"?only_confirmed=true" ||
			req.Header.Get("TRON-PRO-API-KEY") != key {
			t.Fatal("account request did not use the confirmed route and active credential")
		}
		body := `{"success":true,"data":[{"balance":0,"trc20":[{"` + USDTContract + `":"9007199254740993"}]}]}`
		return &http.Response{StatusCode: status, Header: http.Header{"Retry-After": {"60"}},
			Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})
	c.BindPreviewQuota429(func(_ context.Context, delay time.Duration) error {
		durable++
		if delay != time.Minute || c.QuotaRetryAt().IsZero() {
			t.Fatal("durable observation preceded local cooldown")
		}
		return nil
	})

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := c.pacer.begin(ctx); err != nil {
		t.Fatal(err)
	}
	waiting := make(chan error, 1)
	go func() { waiting <- c.pacer.begin(ctx) }()
	waitFinancialQueued(t, c.pacer)
	_, _, err = c.AccountBalance(ctx, balanceFixtureHex)
	c.pacer.end()
	if e := <-waiting; e != nil {
		t.Fatal(e)
	}
	c.pacer.end()
	if !errors.Is(err, errPreviewDeferred) || starts != 0 {
		t.Fatalf("optional account request overtook financial demand: %v, %d starts", err, starts)
	}

	cancelled, stop := context.WithCancel(ctx)
	stop()
	if _, _, err := c.AccountBalance(cancelled, balanceFixtureHex); !errors.Is(err, context.Canceled) || starts != 0 {
		t.Fatalf("canceled account read used provider quota: %v, %d starts", err, starts)
	}
	if trx, usdt, err := c.AccountBalance(ctx, balanceFixtureHex); err != nil || trx != "0" || usdt != "9007199254740993" {
		t.Fatalf("confirmed account result: %q %q, %v", trx, usdt, err)
	}

	status = http.StatusServiceUnavailable
	if trx, usdt, err := c.AccountBalance(ctx, balanceFixtureHex); err == nil || trx != "" || usdt != "" {
		t.Fatal("failed account endpoint produced amounts")
	}
	if _, _, err := c.AccountBalance(ctx, balanceFixtureHex); err == nil || starts != 2 || durable != 0 {
		t.Fatal("optional endpoint cooldown was ignored or persisted as an account-wide hold")
	}
	if err := c.pacer.begin(ctx); err != nil {
		t.Fatalf("account endpoint outage paused financial gate: %v", err)
	}
	c.pacer.balanceCoolingUntil = time.Time{}
	c.pacer.end()

	status = http.StatusTooManyRequests
	if _, _, err := c.AccountBalance(ctx, balanceFixtureHex); err == nil {
		t.Fatal("account 429 was accepted")
	}
	var denied *HTTPError
	if _, err := c.Head(ctx); !errors.As(err, &denied) || denied.Status != status || durable != 1 || starts != 3 {
		t.Fatalf("account 429 bypassed shared cooldown: %v, durable %d, starts %d", err, durable, starts)
	}
	if _, _, err := c.AccountBalance(ctx, balanceFixtureHex); !errors.As(err, &denied) || durable != 1 || starts != 3 {
		t.Fatal("local rejection started HTTP or repeated the durable notification")
	}
}

func TestTRONAccountBalanceRedirectAndBodyLimit(t *testing.T) {
	c, err := newClient("synthetic-account-key", 0)
	if err != nil {
		t.Fatal(err)
	}
	starts, status := 0, http.StatusTemporaryRedirect
	c.balanceHTTP.Transport = pacingRoundTrip(func(req *http.Request) (*http.Response, error) {
		starts++
		body := ""
		if status == http.StatusOK {
			body = `{"success":true,"data":[{"balance":0}]}` + strings.Repeat(" ", 512<<10)
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Location": {"https://unsafe.invalid/"}},
			Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})
	if _, _, err := c.AccountBalance(t.Context(), balanceFixtureHex); err == nil || starts != 1 {
		t.Fatal("account request followed redirect")
	}
	status = http.StatusOK
	if _, _, err := c.AccountBalance(t.Context(), balanceFixtureHex); err == nil || starts != 2 {
		t.Fatal("oversized account response was accepted")
	}
}
