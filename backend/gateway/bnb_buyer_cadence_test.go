package gateway

import (
	"slices"
	"sort"
	"testing"
	"time"
)

func TestBNBPreviewCadenceNoBankingOrBurst(t *testing.T) {
	now := time.Unix(1800000000, 0)
	var b bnbPreviewBudget
	if got := b.pause(now, false); got != 8*time.Second {
		t.Fatalf("idle poll %s", got)
	}
	if !b.allow(now) || b.allow(now) || b.allow(now.Add(61*time.Second-time.Nanosecond)) {
		t.Fatal("nonspaced RPC")
	}
	if got := b.pause(now.Add(750*time.Millisecond), false); got != 60250*time.Millisecond {
		t.Fatalf("must wait from start, not finish: %s", got)
	}
	if !b.allow(now.Add(61 * time.Second)) {
		t.Fatal("due sample missed")
	}
	after := now.Add(63 * time.Second)
	if got := b.pause(after, true); got != time.Minute || b.allow(after.Add(time.Minute-time.Nanosecond)) {
		t.Fatalf("incomplete cooldown: %s", got)
	}
	if !b.allow(after.Add(time.Minute)) {
		t.Fatal("sample denied on cooldown boundary")
	}
	after = now.Add(24 * time.Hour)
	if !b.allow(after) || b.allow(after.Add(8*time.Second)) {
		t.Fatal("idle time banked an extra sample")
	}
	var perHour []time.Time
	b = bnbPreviewBudget{}
	for at := now; at.Before(now.Add(4 * time.Hour)); at = at.Add(100 * time.Millisecond) {
		if !b.allow(at) {
			continue
		}
		perHour = append(perHour, at)
		i := sort.Search(len(perHour), func(i int) bool { return perHour[i].After(at.Add(-time.Hour)) })
		if len(perHour)-i > 60 {
			t.Fatalf("rolling quota at %s: %d", at.Sub(now), len(perHour)-i)
		}
	}
}

type cadenceFixture interface {
	allow(time.Time) bool
	pause(time.Time, bool) time.Duration
}

// Model the buyer polling schedule, including repeated attempts when
// its rolling-hour ring is full. Not a proposal to restore this code.
type previousBNBPreviewCadence struct {
	starts [60]time.Time
	next   int
}

func (b *previousBNBPreviewCadence) allow(t time.Time) bool {
	if s := b.starts[b.next]; !s.IsZero() && t.Before(s.Add(time.Hour)) {
		return false
	}
	b.starts[b.next] = t
	b.next = (b.next + 1) % len(b.starts)
	return true
}
func (*previousBNBPreviewCadence) pause(_ time.Time, failed bool) time.Duration {
	if failed {
		return time.Minute
	}
	return 8 * time.Second
}

type bnbCadenceStats struct {
	starts, hinted, payments int
	gap, p95Opportunity      time.Duration
	p50Status, p95Status     time.Duration
}

func simulateBNBBuyerPhases(b cadenceFixture, proof, finality, tip time.Duration, proofFails bool) bnbCadenceStats {
	// Continuous synthetic demand. Base-tip/chain and buyer polling phases
	// are varied independently over the eight quarter-hours. Source start
	// times have a realistic small no-hit overhead; only the matched hit
	// incurs the proof latency. This establishes no mainnet/provider SLA.
	const horizon = 2 * time.Hour
	const browser = 5 * time.Second
	const settlement = 2 * time.Second
	epoch := time.Unix(1800000000, 0)
	var starts []time.Duration
	var s bnbCadenceStats
	for at := epoch; at.Before(epoch.Add(horizon + time.Hour)); {
		if b.allow(at) {
			if off := at.Sub(epoch); off < horizon {
				s.starts++
			}
			starts = append(starts, at.Sub(epoch))
			at = at.Add(125 * time.Millisecond)
		}
		at = at.Add(b.pause(at, false))
	}
	var sampleLags []time.Duration
	firstStates := make(map[time.Duration]int)
	nextPoll := func(at, phase time.Duration) time.Duration {
		if at <= phase {
			return phase
		}
		return phase + ((at-phase+browser-1)/browser)*browser
	}
	i := 0
	for paidOnChain := time.Duration(0); paidOnChain < horizon; paidOnChain += 50 * time.Millisecond {
		for starts[i] < paidOnChain {
			i++
		}
		wait := starts[i] - paidOnChain
		if wait > s.gap {
			s.gap = wait
		}
		sampleLags = append(sampleLags, wait)
		confirmedByProvider := starts[i] + proof
		finalAt := paidOnChain + finality
		eligible := !proofFails && wait < tip && confirmedByProvider < finalAt
		for buyerPhase := time.Duration(0); buyerPhase < browser; buyerPhase += 125 * time.Millisecond {
			s.payments++
			first := nextPoll(finalAt+settlement, buyerPhase)
			displayAt := nextPoll(confirmedByProvider, buyerPhase)
			if eligible && displayAt < confirmedByProvider+bnbPreviewHintTTL && displayAt < first {
				s.hinted++
				first = displayAt
			}
			firstStates[first-paidOnChain]++
		}
	}
	percentile := func(d []time.Duration, p int) time.Duration { slices.Sort(d); return d[len(d)*p/100] }
	s.p95Opportunity = percentile(sampleLags, 95)
	var latencies []time.Duration
	for lag := range firstStates {
		latencies = append(latencies, lag)
	}
	slices.Sort(latencies)
	for i, n := 0, 0; i < len(latencies); i++ {
		lag := latencies[i]
		n += firstStates[lag]
		if s.p50Status == 0 && n > s.payments/2 {
			s.p50Status = lag
		}
		if n > s.payments*95/100 {
			s.p95Status = lag
			break
		}
	}
	return s
}

func TestBNBPreviewCadenceAndFirstAccurateBuyerStatus(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		proof, finality, tip time.Duration
		fails                bool
	}{
		{"short finality window", 620 * time.Millisecond, 1300 * time.Millisecond, 450 * time.Millisecond, false},
		{"longer window", 310 * time.Millisecond, 2400 * time.Millisecond, 750 * time.Millisecond, false},
		{"proof arrives after finality", 1700 * time.Millisecond, 1300 * time.Millisecond, 450 * time.Millisecond, false},
		{"source failure", 620 * time.Millisecond, 1300 * time.Millisecond, 450 * time.Millisecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := simulateBNBBuyerPhases(&previousBNBPreviewCadence{}, tc.proof, tc.finality, tc.tip, tc.fails)
			b := simulateBNBBuyerPhases(&bnbPreviewBudget{}, tc.proof, tc.finality, tc.tip, tc.fails)
			t.Logf("old/new: samples %d/%d, worst wait for next sample %v/%v, p95 opportunity %v/%v; hints %d/%d of %d checkouts, first accurate buyer status p50 %v/%v p95 %v/%v", a.starts, b.starts, a.gap, b.gap, a.p95Opportunity, b.p95Opportunity, a.hinted, b.hinted, b.payments, a.p50Status, b.p50Status, a.p95Status, b.p95Status)
			if a.gap < 50*time.Minute || b.gap > 61*time.Second || b.starts > 120 || b.starts < 118 {
				t.Fatal("pacing regression", a, b)
			}
			if tc.fails || tc.proof >= tc.finality {
				if a.hinted != 0 || b.hinted != 0 || a.p50Status != b.p50Status || a.p95Status != b.p95Status {
					t.Fatal("must fall back to unchanged Paid", a, b)
				}
			} else if a.hinted == 0 || b.hinted == 0 || b.p95Status != a.p95Status {
				t.Fatal("unexpected broad first-status change under rare hint coverage", a, b)
			}
		})
	}
}
