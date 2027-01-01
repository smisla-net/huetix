package owner

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const ltcBalanceEndpoint = "https://ccnodes.net/explorer/v1/litecoin/address/"

// Both explicit balance routes share this process-local gate. Scanner traffic
// and balances of other networks have their own request paths.
var ltcWalletBalances = ltcBalanceGate{slot: make(chan struct{}, 1)}

type ltcBalanceGate struct {
	slot         chan struct{}
	next, paused time.Time // accessed only while holding slot
}

// Keep only an offset into the current owner's ordered LTC rows. A refresh
// never reuses a balance or sends an address from an earlier snapshot.
type ltcBalanceCursor struct {
	next int // protected by the same slot as the provider request
}

func (s *Service) ltcCursor(projectID string) *ltcBalanceCursor {
	if projectID != "" {
		return &ltcBalanceCursor{}
	}
	return &s.ltcOverview
}

func requestLitecoinBalance(ctx context.Context, endpoint string, out *confirmedAddressBalance) balanceReadResult {
	return requestBalance(ctx, endpoint, "", "", nil, out)
}

func (g *ltcBalanceGate) load(ctx context.Context, wallets []walletBalance, cursor *ltcBalanceCursor, request func(context.Context, string, *confirmedAddressBalance) balanceReadResult) {
	var pending []*walletBalance
	for i := range wallets {
		if wallets[i].Network == "litecoin" {
			pending = append(pending, &wallets[i])
		}
	}
	for range pending {
		if !g.read(ctx, pending, cursor, request) {
			return
		}
	}
}

// False stops this snapshot's LTC reads, leaving any remaining amounts
// unknown. Even concurrent snapshots wait for the previous HTTP verdict.
func (g *ltcBalanceGate) read(ctx context.Context, pending []*walletBalance, cursor *ltcBalanceCursor, request func(context.Context, string, *confirmedAddressBalance) balanceReadResult) bool {
	select {
	case <-ctx.Done():
		return false
	case g.slot <- struct{}{}:
		defer func() { <-g.slot }()
	}
	now := time.Now()
	if now.Before(g.paused) {
		return false
	}
	if wait := g.next.Sub(now); wait > 0 {
		if deadline, ok := ctx.Deadline(); ok && !g.next.Before(deadline) {
			return false
		}
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
		}
	}
	if ctx.Err() != nil {
		return false
	}

	// Choose only after admission. Concurrent overview requests share their
	// place in line but each may visit its own rows at most once.
	i := cursor.next % len(pending)
	for pending[i] == nil {
		i = (i + 1) % len(pending)
	}
	wallet := pending[i]
	pending[i] = nil
	var reply confirmedAddressBalance
	result := request(ctx, ltcBalanceEndpoint+url.PathEscape(wallet.Address), &reply)
	now = time.Now()
	// Measure the gap from completion so even network setup and a slow
	// response cannot compress the starts of two adjacent requests.
	g.next = now.Add(time.Second)
	if result.limited {
		g.paused = litecoinBalanceRetryAt(now, result.retryAfter)
		return false
	}
	cursor.next = (i + 1) % len(pending)
	if result.ok {
		wallet.applyConfirmed("LTC", reply)
	}
	return ctx.Err() == nil
}

func litecoinBalanceRetryAt(now time.Time, header string) time.Time {
	header = strings.TrimSpace(header)
	if seconds, err := strconv.ParseUint(header, 10, 64); err == nil && seconds > 0 && seconds <= math.MaxInt64/uint64(time.Second) {
		return now.Add(time.Duration(seconds) * time.Second)
	}
	if until, err := http.ParseTime(header); err == nil && until.After(now) {
		return until
	}
	return now.Add(time.Minute)
}
