package owner

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type ltcBalanceTestTransport func(*http.Request) (*http.Response, error)

func (rt ltcBalanceTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return rt(req)
}

func litecoinBalanceFixture(addresses ...string) []walletBalance {
	wallets := make([]walletBalance, 0, len(addresses))
	for _, address := range addresses {
		wallets = append(wallets, walletBalance{Network: "litecoin", Address: address, Amounts: map[string]string{}})
	}
	return wallets
}

func litecoinBalanceFixtureRequest(t *testing.T, reply func(address string) (int, string, string)) func(context.Context, string, *confirmedAddressBalance) balanceReadResult {
	t.Helper()
	client := &http.Client{Transport: ltcBalanceTestTransport(func(req *http.Request) (*http.Response, error) {
		const endpoint = "https://ccnodes.net/explorer/v1/litecoin/address/"
		address, ok := strings.CutPrefix(req.URL.String(), endpoint)
		if !ok || address == "" || req.Method != http.MethodGet || len(req.Header) != 0 {
			t.Error("unexpected address request")
			return nil, fmt.Errorf("unexpected address request")
		}
		status, hint, body := reply(address)
		header := make(http.Header)
		if hint != "" {
			header.Set("Retry-After", hint)
		}
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	return func(ctx context.Context, endpoint string, out *confirmedAddressBalance) balanceReadResult {
		return readBalance(ctx, client, endpoint, "", "", nil, out)
	}
}

func litecoinBalanceZero(address string) string {
	return fmt.Sprintf(`{"address":%q,"chain_stats":{"funded_txo_sum":7,"spent_txo_sum":7}}`, address)
}

func TestLitecoinWalletBalancesPaceAcrossSnapshots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := ltcBalanceGate{slot: make(chan struct{}, 1)}
		starts := make(chan time.Time, 2)
		request := litecoinBalanceFixtureRequest(t, func(address string) (int, string, string) {
			starts <- time.Now()
			time.Sleep(200 * time.Millisecond)
			return http.StatusOK, "", litecoinBalanceZero(address)
		})
		first, second := litecoinBalanceFixture("first"), litecoinBalanceFixture("second")
		var snapshots sync.WaitGroup
		snapshots.Go(func() { gate.load(t.Context(), first, &ltcBalanceCursor{}, request) })
		start := <-starts
		snapshots.Go(func() { gate.load(t.Context(), second, &ltcBalanceCursor{}, request) })
		next := <-starts
		snapshots.Wait()
		if delta := next.Sub(start); delta != 1200*time.Millisecond {
			t.Errorf("second start after %s, want 1.2s", delta)
		}
		if first[0].Amounts["LTC"] != "0" || second[0].Amounts["LTC"] != "0" {
			t.Errorf("confirmed zero must survive: %v and %v", first[0].Amounts, second[0].Amounts)
		}
	})
}

func TestLitecoinWalletBalancesShare429AcrossSnapshots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := ltcBalanceGate{slot: make(chan struct{}, 1)}
		started, release := make(chan struct{}), make(chan struct{})
		wire := make(chan string, 8)
		request := litecoinBalanceFixtureRequest(t, func(address string) (int, string, string) {
			wire <- address
			if address == "limited" {
				close(started)
				<-release
				return http.StatusTooManyRequests, "120", `{"ignored":true}`
			}
			return http.StatusOK, "", litecoinBalanceZero(address)
		})
		first := litecoinBalanceFixture("confirmed", "limited", "remaining")
		concurrent := litecoinBalanceFixture("concurrent")
		var snapshots sync.WaitGroup
		snapshots.Go(func() { gate.load(t.Context(), first, &ltcBalanceCursor{}, request) })
		<-started
		snapshots.Go(func() { gate.load(t.Context(), concurrent, &ltcBalanceCursor{}, request) })
		// The limit applies even when the previous GET has been on the
		// wire longer than the spacing interval and its response is pending.
		time.Sleep(2 * time.Second)
		during := len(wire)
		close(release)
		snapshots.Wait()
		if during != 2 || len(wire) != 2 || <-wire != "confirmed" || <-wire != "limited" {
			t.Fatalf("unexpected wire requests, including a retry or a bypass")
		}
		if first[0].Amounts["LTC"] != "0" || len(first[1].Amounts)+len(first[2].Amounts)+len(concurrent[0].Amounts) != 0 {
			t.Fatalf("want partial snapshot with confirmed zero: %v, %v", first, concurrent)
		}
		after := litecoinBalanceFixture("after")
		time.Sleep(119 * time.Second)
		gate.load(t.Context(), after, &ltcBalanceCursor{}, request)
		if len(wire) != 0 || len(after[0].Amounts) != 0 {
			t.Fatal("request admitted before Retry-After")
		}
		time.Sleep(time.Second)
		gate.load(t.Context(), after, &ltcBalanceCursor{}, request)
		if len(wire) != 1 || <-wire != "after" || after[0].Amounts["LTC"] != "0" {
			t.Fatal("new explicit request did not recover at the Retry-After boundary")
		}
	})
}

func TestLitecoinWalletBalancesHonorDeadlineAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := ltcBalanceGate{slot: make(chan struct{}, 1)}
		calls := make(chan string, 32)
		request := litecoinBalanceFixtureRequest(t, func(address string) (int, string, string) {
			calls <- address
			return http.StatusOK, "", litecoinBalanceZero(address)
		})
		gate.load(t.Context(), litecoinBalanceFixture("first"), &ltcBalanceCursor{}, request)
		ctx, cancel := context.WithCancel(t.Context())
		go gate.load(ctx, litecoinBalanceFixture("canceled"), &ltcBalanceCursor{}, request)
		synctest.Wait()
		cancel()
		synctest.Wait()
		if len(calls) != 1 || <-calls != "first" {
			t.Fatal("canceled pacing wait started a request")
		}

		wallets := litecoinBalanceFixture(make([]string, 17)...)
		for i := range wallets {
			wallets[i].Address = fmt.Sprint(i)
		}
		time.Sleep(time.Second)
		ctx, cancel = context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		gate.load(ctx, wallets, &ltcBalanceCursor{}, request)
		if len(calls) != 15 || wallets[14].Amounts["LTC"] != "0" || len(wallets[15].Amounts)+len(wallets[16].Amounts) != 0 {
			t.Fatal("balance sweep bypassed its budget or discarded a completed read")
		}
	})
}

func TestLitecoinWalletBalanceRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		header string
		delay  time.Duration
	}{
		{" 17 ", 17 * time.Second},
		{"86401", 24*time.Hour + time.Second},
		{now.Add(4 * time.Hour).Format(http.TimeFormat), 4 * time.Hour},
		{now.Add(-time.Second).Format(http.TimeFormat), time.Minute},
		{"", time.Minute},
		{"0", time.Minute},
		{"-30", time.Minute},
		{"not a date", time.Minute},
		{"9223372037", time.Minute},
		{"18446744073709551616", time.Minute},
	} {
		if got := litecoinBalanceRetryAt(now, tt.header).Sub(now); got != tt.delay {
			t.Errorf("Retry-After %q: %v, want %v", tt.header, got, tt.delay)
		}
	}
}

func TestLitecoinWalletBalancesContinueOverview(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := ltcBalanceGate{slot: make(chan struct{}, 1)}
		var owner, other Service
		var calls []string
		request := litecoinBalanceFixtureRequest(t, func(address string) (int, string, string) {
			calls = append(calls, address)
			return http.StatusOK, "", litecoinBalanceZero(address)
		})
		overview := func() []walletBalance {
			rows := litecoinBalanceFixture(make([]string, 17)...)
			for i := range rows {
				rows[i].Address = fmt.Sprint(i)
			}
			// Non-LTC rows neither consume a turn nor change response order.
			return slices.Insert(rows, 8, walletBalance{Network: "bitcoin", Address: "btc"})
		}
		refresh := func(rows []walletBalance) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			gate.load(ctx, rows, owner.ltcCursor(""), request)
		}
		first := overview()
		refresh(first)
		if len(calls) != 15 || calls[14] != "14" || len(first[16].Amounts)+len(first[17].Amounts) != 0 {
			t.Fatalf("first refresh did not stop at the deadline: %v", calls)
		}

		// Project-specific or other owners' requests cannot move this cursor.
		gate.load(t.Context(), litecoinBalanceFixture("scoped"), owner.ltcCursor("project"), request)
		gate.load(t.Context(), litecoinBalanceFixture("other"), other.ltcCursor(""), request)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		gate.load(ctx, overview(), owner.ltcCursor(""), request)
		time.Sleep(time.Minute)
		if len(calls) != 17 || calls[15] != "scoped" || calls[16] != "other" {
			t.Fatalf("unexpected request before explicit refresh: %v", calls)
		}

		next := overview()
		next[16].Address = "updated"
		refresh(next)
		if len(calls) != 32 || calls[17] != "updated" || calls[18] != "16" || calls[19] != "0" {
			t.Fatalf("next refresh did not resume on the current rows: %v", calls)
		}
		if next[8].Address != "btc" || next[16].Amounts["LTC"] != "0" || next[17].Amounts["LTC"] != "0" ||
			first[15].Amounts["LTC"] != "0" || len(next[15].Amounts) != 0 {
			t.Fatal("snapshot reordered, lost zero or reused an earlier amount")
		}
		shorter := litecoinBalanceFixture("new")
		refresh(shorter)
		if len(calls) != 33 || calls[32] != "new" || shorter[0].Amounts["LTC"] != "0" {
			t.Fatal("a smaller directory must not read old rows")
		}
	})
}

func TestLitecoinWalletBalancesInterleavedOverviews(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := ltcBalanceGate{slot: make(chan struct{}, 1)}
		var owner Service
		var snapshots sync.WaitGroup
		var calls []string
		request := litecoinBalanceFixtureRequest(t, func(address string) (int, string, string) {
			calls = append(calls, address)
			time.Sleep(50 * time.Millisecond)
			return http.StatusOK, "", litecoinBalanceZero(address)
		})
		first, second := litecoinBalanceFixture("a", "b", "c", "d"), litecoinBalanceFixture("a", "b", "c", "d")
		for _, rows := range [][]walletBalance{first, second} {
			snapshots.Go(func() { gate.load(t.Context(), rows, owner.ltcCursor(""), request) })
		}
		snapshots.Wait()
		if len(calls) != 8 || strings.Join(calls[:4], "") != "abcd" {
			t.Fatalf("concurrent snapshots repeated the first page: %v", calls)
		}
		for _, rows := range [][]walletBalance{first, second} {
			for _, row := range rows {
				if row.Amounts["LTC"] != "0" {
					t.Fatalf("duplicate read left a hole: %v", calls)
				}
			}
		}
	})
}

func TestLitecoinWalletBalancesResumeAfterQuota(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := ltcBalanceGate{slot: make(chan struct{}, 1)}
		var owner Service
		var calls []string
		request := litecoinBalanceFixtureRequest(t, func(address string) (int, string, string) {
			calls = append(calls, address)
			if len(calls) == 2 {
				return http.StatusTooManyRequests, "10", ""
			}
			return http.StatusOK, "", litecoinBalanceZero(address)
		})
		for _, delay := range []time.Duration{0, 9 * time.Second, time.Second} {
			time.Sleep(delay)
			gate.load(t.Context(), litecoinBalanceFixture("a", "b", "c"), owner.ltcCursor(""), request)
		}
		if got := strings.Join(calls, ""); got != "abbca" {
			t.Fatalf("resume after quota: %s", got)
		}
	})
}
