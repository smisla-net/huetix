package scanner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestWorkspaceTokenPollKeepsReadinessAndRecoveryWindows(t *testing.T) {
	w, err := NewWorkspaceWorker(new(sql.DB), "https://rpc.example.com", Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer w.source.Close()
	now := time.Now()
	atHead := Status{LastCheck: now, LastPassOK: true, Cursor: 120, Finalized: 120}
	if d := w.pollDelay(true, nil, atHead); d != 5*time.Second {
		t.Fatalf("synced interval = %v", d)
	}
	if !w.recipientReadSourceReadyAt(atHead, now.Add(24*time.Second)) ||
		w.recipientReadSourceReadyAt(atHead, now.Add(24*time.Second+time.Nanosecond)) {
		t.Fatal("the scheduling interval changed the issuance cutoff")
	}
	for _, st := range []Status{
		{},
		{LastPassOK: true, Cursor: 120, Finalized: 120, GapReason: "history"},
		{LastPassOK: true, Cursor: 120, Finalized: 120, RecoveryState: "cooldown"},
		{LastPassOK: true, Cursor: 120, Finalized: 119},
		{Cursor: 120, Finalized: 120},
	} {
		if d := w.pollDelay(false, nil, st); d != 2*time.Second {
			t.Fatalf("unresolved status %+v delayed by %v", st, d)
		}
	}
	if w.pollDelay(false, ErrUnavailable, atHead) != 2*time.Second {
		t.Fatal("an old observation slowed recovery")
	}
	atHead.Finalized, atHead.Lag = 140, 20
	if w.pollDelay(true, nil, atHead) != 10*time.Millisecond {
		t.Fatal("backlog must keep the short continuation interval")
	}
}

func TestPreviewCanWakeOnlyTheIdlePartOfAWorkspacePoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &Worker{cfg: Config{Poll: 2 * time.Second}, previewWake: make(chan struct{}, 1)}
		st := Status{LastPassOK: true, Cursor: 100, Finalized: 100}
		wait := func(want time.Duration) {
			t.Helper()
			start := time.Now()
			w.waitForPoll(t.Context(), true, nil, st)
			if elapsed := time.Since(start); elapsed != want {
				t.Fatalf("wait = %v, want %v", elapsed, want)
			}
		}
		wait(5 * time.Second)
		w.previewWake <- struct{}{}
		wait(2 * time.Second)
		time.AfterFunc(3*time.Second, func() { w.previewWake <- struct{}{} })
		wait(3 * time.Second)
		st.RecoveryState, st.RetryAt = "cooldown", time.Now().Add(40*time.Second)
		w.previewWake <- struct{}{}
		wait(40 * time.Second)
	})
}

func TestWorkerRetainsIndependentProviderLearning(t *testing.T) {
	p, r := newPreconfirmFixture(t), newPreconfirmFixture(t)
	w, err := NewWorkerWithReserve(new(sql.DB), p.worker.source.endpoint, r.worker.source.endpoint, Config{MaxBlocks: 512, PrimaryHistoryMaxAge: time.Hour, ReserveHistoryMaxAge: 3 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer w.source.Close()
	defer w.reserve.Close()
	if w.scanner.historyMaxAgeSeconds != 3600 || w.reserveScanner.historyMaxAgeSeconds != 10800 {
		t.Fatal("configured history coverage was not pinned to its own scanner")
	}
	w.scanner.learned.Store(4)
	if w.reserveScanner.learned.Load() != 0 || w.reserveScanner.MaxBlocks != 512 || w.scanner == w.reserveScanner {
		t.Fatal("primary limitations leaked into the independent reserve")
	}
	w.reserveScanner.learned.Store(128)
	if w.scanner.learned.Load() != 4 {
		t.Fatal("reserve training changed primary's policy")
	}
}

func setupWorkerObservationFixture(t *testing.T) (p, r *preconfirmFixture, w *Worker, c ConfirmationCandidate) {
	t.Helper()
	p, r = newPreconfirmFixture(t), newPreconfirmFixture(t)
	w, c = p.worker, p.invoice()
	w.reserve = r.worker.source
	var err error
	w.selector, err = NewFailover(w.source, w.reserve)
	if err != nil {
		t.Fatal(err)
	}
	markTestPass(w, 0)
	return
}

// Only this fixture models completion of a successful durable pass. It
// exercises the observation race without concurrently mutating invoice data.
func markTestPass(w *Worker, lane int) {
	w.selector.report(lane, "ready", time.Time{})
	st := w.selector.Status()
	w.mu.Lock()
	w.status.CheckedGeneration = st.Generation
	w.status.LastPassOK = true
	w.status.LastCheck = time.Now()
	w.mu.Unlock()
}

func TestWorkerChangesProvisionalObservationOnlyAfterQualifiedLane(t *testing.T) {
	p, r, w, c := setupWorkerObservationFixture(t)
	ctx := context.Background()
	if err := w.ObserveConfirming(ctx, []ConfirmationCandidate{c}); err != nil || !w.IsConfirming(c) || p.receipts.Load() != 1 {
		t.Fatal("exact candidate was not observed on the primary", err)
	}
	w.selector.report(1, "switching", time.Time{})
	if w.IsConfirming(c) {
		t.Fatal("prior lane leaked during qualification")
	}
	if err := w.ObserveConfirming(ctx, []ConfirmationCandidate{c}); err != nil || r.calls.Load() != 0 || w.IsConfirming(c) {
		t.Fatal("buyer observation used an unqualified reserve", err)
	}
	markTestPass(w, 1)
	w.mu.Lock()
	w.status.LastPassOK = false
	w.mu.Unlock()
	if w.sourceChecked(w.Status()) || w.IsConfirming(c) {
		t.Fatal("hint was visible before the selected pass was known")
	}
	markTestPass(w, 1)
	w.confirmations.mu.Lock()
	w.confirmations.next = time.Time{} // simulate the next shared cadence
	w.confirmations.mu.Unlock()
	if err := w.ObserveConfirming(ctx, []ConfirmationCandidate{c}); err != nil || !w.IsConfirming(c) ||
		r.receipts.Load() != 1 || p.receipts.Load() != 1 {
		t.Fatal("one fresh reserve observation should re-enable the hint", err)
	}
}

func TestWorkerNeverPublishesAnOldLaneProbeAfterSwitch(t *testing.T) {
	p, r, w, c := setupWorkerObservationFixture(t)
	p.entered, p.resume = make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- w.ObserveConfirming(context.Background(), []ConfirmationCandidate{c}) }()
	select {
	case <-p.entered:
		w.selector.report(1, "switching", time.Time{})
		markTestPass(w, 1)
		close(p.resume)
	case <-time.After(2 * time.Second):
		close(p.resume)
		t.Fatal("never reached isolated primary probe")
	}
	if err := <-done; err != nil || p.receipts.Load() != 1 || r.calls.Load() != 0 || w.IsConfirming(c) {
		t.Fatal("old in-flight observation was published under a new lane", err)
	}
}

type admissionWorkerStore struct {
	trace *[]string
	rows  []Cursor
	reply error
}

func (s admissionWorkerStore) Snapshot(context.Context) ([]Cursor, error) {
	*s.trace = append(*s.trace, "snapshot")
	return s.rows, nil
}

func (s admissionWorkerStore) CommitRange(context.Context, []Cursor, Header, []Event) error {
	*s.trace = append(*s.trace, "commit")
	return s.reply
}

func (s admissionWorkerStore) commitAdmissionRange(context.Context, []Cursor, Header, []Event) error {
	*s.trace = append(*s.trace, "admission_commit")
	return s.reply
}

func (s admissionWorkerStore) RegisterNew(context.Context, Header) error {
	*s.trace = append(*s.trace, "register")
	return nil
}

func (s admissionWorkerStore) Halt(context.Context, []Cursor, Header) error {
	*s.trace = append(*s.trace, "halt")
	return nil
}

type admissionWorkerSource struct {
	Source
	trace  *[]string
	mutate func(Header) Header
}

func (s admissionWorkerSource) Header(_ context.Context, h uint64) (Header, error) {
	*s.trace = append(*s.trace, fmt.Sprintf("header:%d", h))
	if s.mutate != nil {
		return s.mutate(hd(h)), nil
	}
	return hd(h), nil
}

func (s admissionWorkerSource) Logs(_ context.Context, _, _ uint64, _ []string) ([]Log, error) {
	*s.trace = append(*s.trace, "logs")
	return []Log{}, nil
}

func TestWorkerChecksNumericalHeadBeforeFirstAdmission(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(Header) Header
		want   error
		trace  []string
	}{
		{"contradictory hash", func(h Header) Header { h.Hash = hd(99).Hash; return h }, ErrAdmissionContradiction, []string{"header:12"}},
		{"contradictory timestamp", func(h Header) Header { h.Time++; return h }, ErrAdmissionContradiction, []string{"header:12"}},
		{"verified", nil, nil, []string{"header:12", "snapshot", "register"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var trace []string
			s := &Scanner{MaxBlocks: 1, GroupSize: 1}
			source := admissionWorkerSource{trace: &trace, mutate: tc.mutate}
			ok, err := runPinnedRange(t.Context(), s, source, hd(12), admissionWorkerStore{trace: &trace}, PinnedPass{NewAdmission: true})
			if ok || !errors.Is(err, tc.want) || !slices.Equal(trace, tc.trace) {
				t.Fatalf("advanced=%v err=%v trace=%v", ok, err, trace)
			}
		})
	}
}

func TestWorkerRegistersAfterAdmissionRangeAndPreservesFailure(t *testing.T) {
	for _, tc := range []struct {
		name        string
		admission   bool
		conflict    bool
		reply, want error
		trace       []string
	}{
		{"completed admission", true, false, nil, nil, []string{"header:12", "snapshot", "header:10", "logs", "header:11", "admission_commit", "register"}},
		{"stale admission CAS", true, false, ErrStale, ErrStale, []string{"header:12", "snapshot", "header:10", "logs", "header:11", "admission_commit"}},
		{"admission evidence conflict", true, false, ErrAdmissionContradiction, ErrAdmissionContradiction, []string{"header:12", "snapshot", "header:10", "logs", "header:11", "admission_commit"}},
		{"admission anchor conflict", true, true, nil, ErrAdmissionContradiction, []string{"header:12", "snapshot", "header:10"}},
		{"established anchor conflict", false, true, nil, ErrFinality, []string{"register", "snapshot", "header:10", "halt"}},
		{"established evidence conflict", false, false, ErrFinality, ErrFinality, []string{"register", "snapshot", "header:10", "logs", "header:11", "commit"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var trace []string
			s := &Scanner{MaxBlocks: 1, GroupSize: 1}
			source := admissionWorkerSource{trace: &trace}
			if tc.conflict {
				source.mutate = func(h Header) Header {
					if h.Height == 10 {
						h.Hash = hd(99).Hash
					}
					return h
				}
			}
			store := admissionWorkerStore{trace: &trace, rows: []Cursor{{Recipient: a, Height: 10, Hash: hd(10).Hash}}, reply: tc.reply}
			pass := PinnedPass{NewAdmission: tc.admission, admissionAnchors: store.rows}
			ok, err := runPinnedRange(t.Context(), s, source, hd(12), store, pass)
			if ok != (tc.want == nil) || !errors.Is(err, tc.want) || !slices.Equal(trace, tc.trace) {
				t.Fatalf("advanced=%v err=%v trace=%v", ok, err, trace)
			}
		})
	}
}
