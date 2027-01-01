package gateway

import (
	"testing"
	"time"
)

// Simulate actual request starts, not just page invocations. The winner can
// defer after any request; expensive passes, idle periods and wire latency
// must not force the optional pacer's 120-start / trailing-15-minute breaker.
func TestTRONPreviewScheduleRollingBudget(t *testing.T) {
	for _, tc := range []struct {
		name  string
		costs []int
		slow  bool
	}{
		{"all empty", []int{1}, false},
		{"one candidate", []int{6}, false},
		{"two candidates", []int{8}, false},
		{"mixed idle and error", []int{0, 0, 0, 0, 0, 8, 1, 6, 3, 1, 0, 2, 0, 8, 4}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var s tronPreviewSchedule
			now := time.Unix(0, 0)
			var window []time.Time
			var peak int
			for i := 0; now.Before(time.Unix(0, 0).Add(6 * time.Hour)); i++ {
				cost := tc.costs[i%len(tc.costs)]
				for j := 0; j < cost; j++ {
					cutoff := now.Add(-15 * time.Minute)
					for len(window) > 0 && !window[0].After(cutoff) {
						window = window[1:]
					}
					window = append(window, now)
					peak = max(peak, len(window))
					if tc.slow {
						now = now.Add(time.Duration((i+j)%6) * 500 * time.Millisecond)
					}
				}
				wait := s.after(now, cost)
				if wait < 6*time.Second {
					t.Fatalf("retry in %s", wait)
				}
				now = now.Add(wait)
			}
			if peak > 112 || peak < 95 {
				t.Fatalf("unexpected rolling peak %d", peak)
			}
			t.Logf("six virtual hours, actual starts peak=%d in any trailing 15m", peak)
		})
	}
}
func TestTRONPreviewScheduleIdleCreditIsBounded(t *testing.T) {
	var s tronPreviewSchedule
	now := time.Unix(0, 0)
	s.after(now, 0)
	now = now.Add(24 * time.Hour)
	if d := s.after(now, 8); d != 36*time.Second {
		t.Fatalf("unbounded credit: %s", d)
	}
	now = now.Add(36 * time.Second)
	if d := s.after(now, 8); d != 72*time.Second {
		t.Fatalf("expensive page uncharged: %s", d)
	}
}
