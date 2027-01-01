package tronscan

import (
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/tron"
)

func TestWorkspaceForwardClock(t *testing.T) {
	midnight := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		offset, observedAge, headAge, want int
	}{
		{0, 0, 58, 48},
		{0, 0, 59, 47},
		{2, 2, 61, 45},
		{5, 5, 64, 42},
		{-42, 5, 62, 42},
		{0, 9, 59, 41},
		{0, 2, 72, 34},
		{0, 1, 121, 30},
		{-1, 8, 70, 30},
	} {
		now := midnight.Add(time.Duration(test.offset) * time.Second)
		got := idleDelay(now, now.Add(-time.Duration(test.observedAge)*time.Second), now.Add(-time.Duration(test.headAge)*time.Second))
		if got != time.Duration(test.want)*time.Second {
			t.Fatalf("schedule %+v gave %s", test, got)
		}
	}
}

func TestWorkspaceKeepsOriginalWindows(t *testing.T) {
	w := NewWorkspaceWorker(nil, nil)
	direct := NewWorker(nil, nil)
	now := time.Date(2026, 2, 1, 23, 58, 10, 0, time.UTC)
	invoice := claim{lane: "invoice", origin: now.Add(-20 * time.Minute).UnixMilli(), until: now.UnixMilli()}
	for _, test := range []struct{ age, interval time.Duration }{
		{-time.Minute, 5 * time.Minute},
		{time.Hour - time.Millisecond, 5 * time.Minute},
		{time.Hour, 30 * time.Minute},
		{24*time.Hour - time.Millisecond, 30 * time.Minute},
		{24 * time.Hour, 24 * time.Hour},
	} {
		h := tron.Header{TimeMS: now.Add(test.age).UnixMilli()}
		for _, elapsed := range []time.Duration{0, 2 * time.Second, 21 * time.Second, 46 * time.Second} {
			at := now.Add(elapsed)
			c := invoice
			d := w.recheckDelay(at, &c, h)
			if c != invoice || d > test.interval+idlePeriod/2 || d < test.interval-idlePeriod/2 {
				t.Fatalf("changed invoice or invalid period at %s: %s", test.age, d)
			}
			if test.interval == 24*time.Hour {
				if d != test.interval {
					t.Fatalf("older invoice no longer scheduled daily: %s", d)
				}
			} else if at.Add(d) != at.Add(d).Truncate(idlePeriod) || direct.recheckDelay(at, &c, h) != 5*time.Minute {
				t.Fatal("unexpected workspace alignment or changed direct profile")
			}
			overlap := w.recheckDelay(at, &claim{lane: "overlap"}, h)
			if overlap < 5*time.Minute-idlePeriod/2 || overlap > 5*time.Minute+idlePeriod/2 {
				t.Fatalf("short overlap schedule lost: %s", overlap)
			}
		}
	}
}
