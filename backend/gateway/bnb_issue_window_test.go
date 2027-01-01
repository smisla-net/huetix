package gateway

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
)

func checkedBNBWindow(t *testing.T, age time.Duration) (*BNBObservationWorker, bnbstore.Issuer, bnbstore.GrossIssueKey) {
	t.Helper()
	p := bnbstore.GrossPilot{Project: "shop", Recipient: "0x" + strings.Repeat("a", 40), WorkspaceGeneration: 7}
	source := bnbsource.NewSharedGrossDirectVerifier(&bnbRefreshRPC{headUnix: time.Now().Add(-age).Unix(), fastRecipient: p.Recipient})
	bound, err := source.Bound(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	pin, err := source.CheckGrossDirectRecipient(t.Context(), bound, p.Recipient)
	if err != nil {
		t.Fatal(err)
	}
	w := &BNBObservationWorker{
		source: source, workspacePilots: map[string]bnbstore.GrossPilot{p.Project: p},
		workspaceProofs: make(map[string]bnbLiveGrossProof),
	}
	w.prepared.Store(true)
	finish := w.beginGrossRefresh()
	key := bnbstore.GrossIssueKey{Project: p.Project, Recipient: p.Recipient, Height: 100, Ticket: "current"}
	w.publishGrossProof(bnbLiveGrossProof{key: key, evidence: pin})
	finish()
	r := &bnbRuntime{observer: w}
	issuer := r.issuer("https://fixture.example.org", &p)
	single := p
	single.WorkspaceGeneration = 0
	if issuer.TrackIssue == nil || r.issuer("https://fixture.example.org", &single).TrackIssue != nil {
		t.Fatal("wrong scheduling scope")
	}
	return w, issuer, key
}

func TestWorkspaceBNBWaitsForConcurrentIssuesOnlyAtCheckedTip(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, issuer, key := checkedBNBWindow(t, 0)
		ready := bnbObservationReport{outcome: bnbOutcomeTipChecked, lagBucket: "zero"}
		start := time.Now()
		other := key
		other.Ticket = "another"
		if issuer.TrackIssue(other) != nil || !w.waitWorkspaceIssues(t.Context(), ready, 1, nil) || !time.Now().Equal(start) {
			t.Fatal("a different proof or an idle scan changed the pause")
		}
		// Leave an idle notification from a request that completed early.
		issuer.TrackIssue(key)()
		first, second := issuer.TrackIssue(key), issuer.TrackIssue(key)
		if first == nil || second == nil {
			t.Fatal("matching issue not tracked")
		}
		for _, tc := range []struct {
			report bnbObservationReport
			n      uint64
			err    error
		}{
			{ready, 0, nil}, {ready, 1, bnbsource.ErrUnavailable},
			{bnbObservationReport{outcome: bnbOutcomeContinuing}, 24, nil},
			{bnbObservationReport{outcome: bnbOutcomeTipChecked, reason: bnbReasonNoEligibleProof}, 1, nil},
		} {
			if !w.waitWorkspaceIssues(t.Context(), tc.report, tc.n, tc.err) || !time.Now().Equal(start) {
				t.Fatal("recovery or a failure was delayed")
			}
		}
		time.Sleep(600 * time.Millisecond)
		go func() {
			time.Sleep(650 * time.Millisecond)
			first()
			time.Sleep(200 * time.Millisecond)
			second()
		}()
		if !w.waitWorkspaceIssues(t.Context(), ready, 1, nil) || time.Since(start) != 1450*time.Millisecond {
			t.Fatal("did not resume when both issues completed")
		}
	})
}

func TestWorkspaceBNBIssueCannotExtendScanOrHoldProof(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, issuer, key := checkedBNBWindow(t, 0)
		ready := bnbObservationReport{outcome: bnbOutcomeTipChecked, lagBucket: "zero"}
		start := time.Now()
		end := issuer.TrackIssue(key)
		defer end()
		time.Sleep(600 * time.Millisecond)
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		if w.waitWorkspaceIssues(ctx, ready, 1, nil) || time.Since(start) != 700*time.Millisecond {
			t.Fatal("cancellation ignored")
		}
		time.Sleep(2 * time.Second)
		late := issuer.TrackIssue(key)
		defer late()
		if !w.waitWorkspaceIssues(t.Context(), ready, 1, nil) || time.Since(start) != 3*time.Second {
			t.Fatal("incoming orders moved the absolute deadline")
		}
		finish := w.beginGrossRefresh()
		finish()
		if live, release := issuer.AcquireProof(key); live != nil || release != nil || issuer.TrackIssue(key) != nil {
			t.Fatal("an active quote kept the gross proof alive")
		}
		if !w.waitWorkspaceIssues(t.Context(), ready, 1, nil) || time.Since(start) != 3*time.Second {
			t.Fatal("a later scan inherited previous callers")
		}
	})
}

func TestWorkspaceBNBIssueNeverRenewsBlockTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, issuer, key := checkedBNBWindow(t, 19*time.Second)
		finish := issuer.TrackIssue(key)
		if finish == nil {
			t.Fatal("missing current publication")
		}
		defer finish()
		time.Sleep(1500 * time.Millisecond)
		if live, release := issuer.AcquireProof(key); live != nil || release != nil || issuer.TrackIssue(key) != nil {
			t.Fatal("a slow quote renewed expired evidence")
		}
	})
}

func TestWorkspaceBNBIssueSchedulingSkipsRevocation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, issuer, key := checkedBNBWindow(t, 0)
		end := issuer.TrackIssue(key)
		defer end()
		w.grossMu.Lock()
		defer w.grossMu.Unlock()
		got := make(chan bool, 1)
		go func() {
			ready := bnbObservationReport{outcome: bnbOutcomeTipChecked, lagBucket: "zero"}
			got <- issuer.TrackIssue(key) == nil && w.waitWorkspaceIssues(t.Context(), ready, 1, nil)
		}()
		synctest.Wait()
		select {
		case skipped := <-got:
			if !skipped {
				t.Fatal("issue scheduling did not yield to revocation")
			}
		default:
			t.Fatal("issue scheduling waited for an observer writer")
		}
	})
}
