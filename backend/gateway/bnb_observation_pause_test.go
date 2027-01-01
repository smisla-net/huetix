package gateway

import (
	"database/sql"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
)

func TestWorkspaceBNBPacedPause(t *testing.T) {
	w, err := newWorkspaceBNBObserver(&sql.DB{}, &bnbsource.Client{})
	if err != nil {
		t.Fatal(err)
	}
	if !w.cfg.ParallelCatchup || w.cfg.MaxBlocks != 46 || w.cfg.Budget != 15*time.Second ||
		bnbsource.WorkspaceDrainBudget != 3*time.Second || bnbsource.MaxCoverageWindow != 4 {
		t.Fatal("workspace recovery needs the bounded verification window")
	}
	if _, err := NewBNBObservationWorker(&sql.DB{}, &bnbsource.Client{}, w.cfg); err == nil {
		t.Fatal("standalone observer accepted the workspace-only block limit")
	}
	ready := bnbObservationReport{outcome: bnbOutcomeTipChecked, lagBucket: "zero"}
	if w.observationPause(ready, 12, nil, 4*time.Second) != 600*time.Millisecond ||
		w.observationPause(ready, 1, nil, 150*time.Millisecond) != 850*time.Millisecond {
		t.Fatal("published proof dwell or poll floor lost")
	}
	ready.reason = bnbReasonNoEligibleProof
	if w.observationPause(ready, 12, nil, 4*time.Second) != time.Second {
		t.Fatal("uncertified tip polled faster")
	}
	const quarter = 250 * time.Millisecond
	const yield = 100 * time.Millisecond
	for _, tc := range []struct {
		lag, n     uint64
		err        error
		used, want time.Duration
	}{
		{9, 24, nil, 2 * time.Second, yield},
		{65, 24, nil, time.Second, yield},
		{1025, 24, nil, quarter, 3 * quarter},
		{8, 24, nil, time.Second, yield},
		{1, 24, nil, time.Second, yield},
		{0, 24, nil, time.Second, time.Second},
		{128, 16, nil, 13 * time.Second, yield},
		{128, 0, nil, time.Second, time.Second},
		{128, 24, bnbsource.ErrRateLimited, time.Second, time.Second},
		{128, 0, bnbsource.ErrRateLimited, time.Second, 2 * time.Second},
		{128, 0, ErrBNBObservationCooling, time.Second, time.Second},
	} {
		var r bnbObservationReport
		r.observeLag(100, 100+tc.lag)
		r.partial(100, 100+tc.lag)
		if got := w.observationPause(r, tc.n, tc.err, tc.used); got != tc.want {
			t.Errorf("lag %d, advanced %d, err %v: got %s want %s", tc.lag, tc.n, tc.err, got, tc.want)
		}
	}
}

func TestWorkspaceBNBPollFloorStartsAfterSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, err := newWorkspaceBNBObserver(&sql.DB{}, &bnbsource.Client{})
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		time.Sleep(150 * time.Millisecond)
		r := bnbObservationReport{outcome: bnbOutcomeContinuing, lagBucket: "9_64", nextPoll: time.Now().Add(w.cfg.MinPoll)}
		time.Sleep(500 * time.Millisecond)
		if got := w.observationPause(r, 24, nil, time.Since(start)); got != 500*time.Millisecond {
			t.Fatalf("next poll would fire before admission: %s", got)
		}
	})
}

func TestBNBObservationPauseOnlyPacedDeepProgress(t *testing.T) {
	fast := BNBObservationConfig{ParallelCatchup: true, MinPoll: time.Second}
	deep := bnbObservationReport{outcome: bnbOutcomeContinuing, lagBucket: "9_64"}
	near := bnbObservationReport{outcome: bnbOutcomeContinuing, lagBucket: "1_8"}
	for _, tc := range []struct {
		cfg           BNBObservationConfig
		r             bnbObservationReport
		n             uint64
		err           error
		elapsed, want time.Duration
	}{
		{fast, deep, 4, nil, 1600 * time.Millisecond, 100 * time.Millisecond},
		{fast, deep, 4, nil, 250 * time.Millisecond, 750 * time.Millisecond},
		{fast, near, 4, nil, 1600 * time.Millisecond, time.Second},
		{fast, deep, 4, bnbsource.ErrRateLimited, 1600 * time.Millisecond, time.Second},
		{fast, deep, 0, bnbsource.ErrRateLimited, 1600 * time.Millisecond, 2 * time.Second},
		{BNBObservationConfig{}, deep, 4, nil, 1600 * time.Millisecond, time.Second},
		{BNBObservationConfig{MaxBlocks: 8}, deep, 8, nil, 1600 * time.Millisecond, time.Second},
	} {
		w := &BNBObservationWorker{cfg: tc.cfg}
		if got := w.observationPause(tc.r, tc.n, tc.err, tc.elapsed); got != tc.want {
			t.Errorf("got %s want %s", got, tc.want)
		}
	}
}
