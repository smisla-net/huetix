package tronscan

import (
	"testing"
	"time"
)

func TestTRONForwardPollBounds(t *testing.T) {
	if got := NewWorker(nil, nil).forwardDelay(); got != 10*time.Second {
		t.Fatalf("stock delay %s", got)
	}
	for _, seconds := range []int{10, 20, 30} {
		w, err := NewWorkerWithForwardPoll(nil, nil, seconds)
		if err != nil || w.forwardDelay() != time.Duration(seconds)*time.Second {
			t.Fatalf("opt-in %ds not accepted: %v", seconds, err)
		}
	}
	for _, seconds := range []int{-1, 0, 9, 31, 120, 1 << 30} {
		if w, err := NewWorkerWithForwardPoll(nil, nil, seconds); err == nil || w != nil {
			t.Fatalf("out-of-range interval %ds accepted", seconds)
		}
	}
}
