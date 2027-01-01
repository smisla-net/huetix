package bnbsource

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	// ErrRateLimited identifies a received HTTP 429 from the selected BNB lane.
	ErrRateLimited = fmt.Errorf("%w: provider HTTP 429", ErrUnavailable)
	// ErrRateCooldown identifies local admission denial with no wire request.
	ErrRateCooldown = fmt.Errorf("%w: provider cooldown", ErrUnavailable)
	// ErrProviderBackoff identifies an HTTP retry window without inferring quota.
	ErrProviderBackoff = fmt.Errorf("%w: provider retry window", ErrUnavailable)
	// ErrRPCQuota identifies a quota refusal in a valid JSON-RPC envelope.
	ErrRPCQuota = fmt.Errorf("%w: provider JSON-RPC quota", ErrUnavailable)
)

const (
	// Reuse the BSC scanner's first no-hint delay and upper bound.
	// Zero and past hints still allow the ordinary BNB poll floor.
	bnbRateFallback = 40 * time.Second
	bnbRateMax      = 24 * time.Hour
	bnbRateFloor    = time.Second
)

func rpcQuotaError(code int64, message string) bool {
	message = strings.ToLower(message)
	return code == 429 || code == -32029 || strings.Contains(message, "rate limit") ||
		strings.Contains(message, "too many requests") || strings.Contains(message, "quota exceeded") ||
		strings.Contains(message, "daily") && (strings.Contains(message, "limit") || strings.Contains(message, "quota"))
}

func retryAfter429(values []string, now time.Time) time.Duration {
	if len(values) != 1 {
		return bnbRateFallback
	}
	raw := strings.Trim(values[0], " 	")
	if raw != "" && strings.Trim(raw, "0123456789") == "" {
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || n > uint64(bnbRateMax/time.Second) {
			return bnbRateMax
		}
		return max(bnbRateFloor, time.Duration(n)*time.Second)
	}
	if at, err := http.ParseTime(raw); err == nil {
		return min(bnbRateMax, max(bnbRateFloor, at.Sub(now)))
	}
	return bnbRateFallback
}

// One gate per transport, including its optional buyer preview. Only deadline
// state is locked. Requests already admitted can still finish; success never
// clears a denial, and a shorter late response cannot shorten the deadline.
type rpcRateGate struct {
	mu    sync.Mutex
	until time.Time
}

func (g *rpcRateGate) blocked(now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return now.Before(g.until)
}

func (g *rpcRateGate) extend(now time.Time, delay time.Duration) {
	next := now.Add(delay)
	g.mu.Lock()
	defer g.mu.Unlock()
	if next.After(g.until) {
		g.until = next
	}
}
