package scanner

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBSCReadyChecksCursorAgainAfterForwardPublication(t *testing.T) {
	sqlFault := errors.New("synthetic readiness SQL failure")
	for _, tc := range []struct {
		name      string
		prepare   string
		readErr   [2]error
		wantErr   error
		want      bool
		wantReads int32
	}{
		{name: "already published during SQL", want: true, wantReads: 2},
		{name: "wait for publication", prepare: "in flight", want: true, wantReads: 2},
		{name: "no publication witness", prepare: "none", wantReads: 1},
		{name: "pass did not advance", prepare: "no advance", wantReads: 1},
		{name: "published tip moved backwards", prepare: "lower tip", wantReads: 1},
		{name: "ahead witness still lags after publication", prepare: "lag", wantReads: 1},
		{name: "source revoked", prepare: "revoked", wantReads: 1},
		{name: "refusal and recovery on same lane", prepare: "source ABA", wantReads: 1},
		{name: "selector moved away and back", prepare: "selector ABA", wantReads: 1},
		{name: "known gap", prepare: "gap", wantReads: 1},
		{name: "gap opened and recovered", prepare: "gap ABA", wantReads: 1},
		{name: "source cooldown", prepare: "cooldown", wantReads: 1},
		{name: "original freshness expired", prepare: "expired", wantReads: 1},
		{name: "publication wait bounded", prepare: "timeout", wantReads: 1},
		{name: "caller cancels wait", prepare: "cancel", wantErr: context.Canceled, wantReads: 1},
		{name: "first cursor absent", readErr: [2]error{sql.ErrNoRows, nil}, wantReads: 1},
		{name: "first cursor SQL failure", readErr: [2]error{sqlFault, nil}, wantErr: sqlFault, wantReads: 1},
		{name: "source revoked during second SQL", prepare: "revoke second", wantReads: 2},
		{name: "original snapshot expires during second SQL", prepare: "expire second", wantReads: 2},
		{name: "second cursor absent", readErr: [2]error{nil, sql.ErrNoRows}, wantReads: 2},
		{name: "second cursor SQL failure", readErr: [2]error{nil, sqlFault}, wantErr: sqlFault, wantReads: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			address := "0x" + strings.Repeat("a1", 20)
			release := make(chan struct{})
			probe := &readyCursorProbe{
				address: address, started: make(chan struct{}, 1), complete: release,
				allowRecovery: tc.wantReads == 2, readErr: tc.readErr,
			}
			db := sql.OpenDB(probe)
			t.Cleanup(func() { db.Close() })
			var reserve string
			if tc.prepare == "selector ABA" {
				reserve = "https://reserve.example.invalid"
			}
			w, err := NewWorkerWithReserve(db, "https://primary.example.invalid", reserve, Config{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(w.source.Close)
			var rpc atomic.Int32
			w.source.client.Transport = readySourceTransport(func(*http.Request) (*http.Response, error) {
				rpc.Add(1)
				return nil, errors.New("readiness unexpectedly made an RPC call")
			})

			start := time.Now()
			var clock atomic.Int64
			clock.Store(start.UnixNano())
			atRetry := make(chan struct{}, 1)
			var calls atomic.Int32
			now := func() time.Time {
				if calls.Add(1) == 2 {
					atRetry <- struct{}{}
				}
				return time.Unix(0, clock.Load())
			}
			w.status = Status{Cursor: 99, Finalized: 99, LastCheck: start, LastPassOK: true}
			if w.selector != nil {
				t.Cleanup(w.reserve.Close)
				w.selector.report(0, "ready", time.Time{})
				w.status.CheckedGeneration = w.selector.Status().Generation
			}
			target := uint64(100)
			if tc.prepare == "lag" {
				target += w.cfg.ReadyMaxLag + 1
			}
			var publication *cursorPublication
			if tc.prepare != "none" {
				publication = w.beginCursorPublication(target)
			}
			publish := func() {
				w.mu.Lock()
				w.status.Cursor, w.status.Finalized = 100, target
				w.status.LastCheck = time.Unix(0, clock.Load())
				switch tc.prepare {
				case "lower tip":
					w.status.Finalized = 98
					w.readyEpoch++
				case "revoked":
					w.status.LastPassOK = false
					w.status.Error = ErrUnavailable.Error()
					w.readyEpoch++
				case "source ABA":
					w.readyEpoch += 2
				case "selector ABA":
					w.selector.report(1, "ready", time.Time{})
					w.selector.report(0, "ready", time.Time{})
					w.status.CheckedGeneration = w.selector.Status().Generation
				case "gap":
					w.status.GapRecipient, w.status.GapReason = address, ErrRange.Error()
				case "gap ABA":
					w.gapEpoch += 2
				case "cooldown":
					w.status.RetryAt = time.Now().Add(time.Minute)
				}
				w.mu.Unlock()
				if publication != nil {
					publication.advanced = tc.prepare != "no advance"
					close(publication.done)
				}
			}

			probe.secondRead = func() {
				switch tc.prepare {
				case "revoke second":
					w.mu.Lock()
					w.status.LastPassOK = false
					w.status.Error = ErrUnavailable.Error()
					w.readyEpoch++
					w.mu.Unlock()
				case "expire second":
					clock.Add(int64(2*w.cfg.Poll + 20*time.Second + time.Nanosecond))
					w.mu.Lock()
					w.status.LastCheck = time.Unix(0, clock.Load())
					w.mu.Unlock()
				}
			}

			type result struct {
				ok  bool
				err error
			}
			got := make(chan result, 1)
			go func() {
				ok, err := w.readyWithClock(ctx, address, now)
				got <- result{ok, err}
			}()
			select {
			case <-probe.started:
			case <-ctx.Done():
				t.Fatal("readiness did not reach the first SQL barrier")
			}
			// The first SELECT already sees height 100. The scanner's public
			// baseline was 99 when the reader entered that SQL statement.
			switch tc.prepare {
			case "in flight", "cancel":
				close(release)
				select {
				case <-atRetry:
				case <-ctx.Done():
					t.Fatal("readiness did not enter the publication retry")
				}
				if tc.prepare == "cancel" {
					cancel()
				} else {
					publish()
				}
			case "timeout":
				close(release)
			default:
				if tc.prepare == "expired" {
					clock.Store(start.Add(2*w.cfg.Poll + 20*time.Second + time.Nanosecond).UnixNano())
				}
				publish()
				close(release)
			}
			select {
			case outcome := <-got:
				if outcome.ok != tc.want || !errors.Is(outcome.err, tc.wantErr) || probe.reads.Load() != tc.wantReads || rpc.Load() != 0 {
					t.Fatalf("forward publication: Ready=%t err=%v reads=%d rpc=%d", outcome.ok, outcome.err, probe.reads.Load(), rpc.Load())
				}
			case <-time.After(2 * time.Second):
				t.Fatal("readiness did not finish after the SQL barrier")
			}
		})
	}
}
