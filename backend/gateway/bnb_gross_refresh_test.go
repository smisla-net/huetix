package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
)

func TestWorkspaceStatusWaitsOnlyForSameRecipientRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const project, recipient = "shop", "wallet"
		w := &BNBObservationWorker{
			workspacePilots: map[string]bnbstore.GrossPilot{project: {Project: project, Recipient: recipient}},
			workspaceProofs: make(map[string]bnbLiveGrossProof),
		}
		w.prepared.Store(true)
		ctx := context.Background()
		begin := func() func() {
			w.workspaceProofs[project] = bnbLiveGrossProof{key: bnbstore.GrossIssueKey{Project: project, Recipient: recipient}}
			return w.beginGrossRefresh()
		}
		finish := begin()
		start := time.Now()
		if len(w.workspaceProofs) != 0 || w.waitForStatusRefresh(ctx, "another", recipient, start) ||
			w.waitForStatusRefresh(ctx, project, "another", start) || !time.Now().Equal(start) {
			t.Fatal("stale proof retained or unrelated scope waited")
		}
		issue := w.captureGrossRefresh(project, recipient)
		done := make(chan bool, 1)
		go func() { done <- w.waitForStatusRefresh(ctx, project, recipient, start) }()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("owner read returned before the probe")
		default:
		}
		time.Sleep(3200 * time.Millisecond)
		finish()
		if !<-done || issue == nil || issue(ctx) {
			t.Fatal("failed refresh must only allow a new status read")
		}
		time.Sleep(time.Millisecond)
		if !w.waitForStatusRefresh(ctx, project, recipient, start) ||
			w.waitForStatusRefresh(ctx, "another", recipient, start) ||
			w.waitForStatusRefresh(ctx, project, recipient, time.Now()) {
			t.Fatal("only a scan completed during this read should permit an immediate retry")
		}
		start = time.Now()
		finish = w.beginGrossRefresh()
		if w.waitForStatusRefresh(ctx, project, recipient, start) || !time.Now().Equal(start) {
			t.Fatal("initial sync or backlog waited without a prior certificate")
		}
		finish()
		finish = begin()
		defer finish()
		short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		if w.waitForStatusRefresh(short, project, recipient, start) || time.Since(start) != 50*time.Millisecond {
			t.Fatal("owner cancellation ignored")
		}
		start = time.Now()
		if w.waitForStatusRefresh(ctx, project, recipient, start) || time.Since(start) != 4*time.Second {
			t.Fatal("an unhealthy probe must bound the wait")
		}
	})
}

func TestBNBGrossRefreshDoesNotTrustFailedOrUnrelatedProbe(t *testing.T) {
	w := BNBObservationWorker{grossRecipient: "one-recipient"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if w.captureGrossRefresh("one-project", "one-recipient") != nil {
		t.Fatal("cold observer exposed a waiter")
	}
	w.prepared.Store(true)
	if w.captureGrossRefresh("one-project", "other-recipient") != nil {
		t.Fatal("another receiving scope exposed a waiter")
	}
	idle := w.captureGrossRefresh("one-project", "one-recipient")
	if idle(context.Background()) {
		t.Fatal("idle observer authorized a retry")
	}
	w.grossMu.Lock()
	contended := make(chan bool, 1)
	go func() {
		waiter := w.captureGrossRefresh("one-project", "one-recipient")
		contended <- waiter != nil || idle(context.Background())
	}()
	select {
	case allowed := <-contended:
		w.grossMu.Unlock()
		if allowed {
			t.Fatal("contended observer authorized a retry")
		}
	case <-time.After(250 * time.Millisecond):
		w.grossMu.Unlock()
		t.Fatal("capturing or checking the refresh blocked on the observer")
	}
	finish := w.beginGrossRefresh()
	replaced := w.captureGrossRefresh("one-project", "one-recipient")
	if replaced(ctx) {
		t.Fatal("cancelled waiter authorized a retry")
	}
	finish()
	if idle(context.Background()) || replaced(context.Background()) {
		t.Fatal("failed probe without fresh evidence authorized a retry")
	}
	later := w.beginGrossRefresh()
	defer later()
	if replaced(context.Background()) {
		t.Fatal("earlier waiter followed a different newer probe")
	}
}

func TestWorkspaceBNBIssueWaitsForItsOwnPublishedProof(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fast := bnbstore.GrossPilot{Project: "fast", Recipient: "0x" + strings.Repeat("a", 40)}
		slow := bnbstore.GrossPilot{Project: "slow", Recipient: "0x" + strings.Repeat("b", 40)}
		ctx := context.Background()
		rpc := &bnbRefreshRPC{
			headUnix: time.Now().Unix(), fastRecipient: fast.Recipient, slowRecipient: slow.Recipient,
			slowStarted: make(chan struct{}), releaseSlow: make(chan struct{}),
		}
		source := bnbsource.NewSharedGrossDirectVerifier(rpc)
		bound, err := source.Bound(ctx)
		if err != nil {
			t.Fatal(err)
		}
		w := &BNBObservationWorker{
			source:          source,
			workspacePilots: map[string]bnbstore.GrossPilot{fast.Project: fast, slow.Project: slow},
			workspaceProofs: make(map[string]bnbLiveGrossProof),
		}
		w.prepared.Store(true)
		finish := w.beginGrossRefresh()
		defer func() {
			close(rpc.releaseSlow)
			finish()
		}()
		slowResult := make(chan error, 1)
		go func() {
			_, err := source.CheckGrossDirectRecipient(ctx, bound, slow.Recipient)
			slowResult <- err
		}()
		<-rpc.slowStarted

		issuer := (&bnbRuntime{observer: w}).issuer("https://fixture.example.org", &fast)
		waitFast := issuer.CaptureProofRefresh(fast.Project)
		waitSlow := w.captureGrossRefresh(slow.Project, slow.Recipient)
		waitCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		fastResult, otherResult := make(chan bool, 1), make(chan bool, 1)
		go func() { fastResult <- waitFast(waitCtx) }()
		go func() { otherResult <- waitSlow(waitCtx) }()
		synctest.Wait()

		pin, err := source.CheckGrossDirectRecipient(ctx, bound, fast.Recipient)
		if err != nil {
			t.Fatal(err)
		}
		key := bnbstore.GrossIssueKey{Project: fast.Project, Recipient: fast.Recipient}
		w.publishGrossProof(bnbLiveGrossProof{key: key, evidence: pin})
		if !<-fastResult {
			t.Fatal("fast issuer exhausted its wait while its own proof was already published")
		}
		select {
		case <-slowResult:
			t.Fatal("unrelated wallet lookup ended before the fast issuer could proceed")
		case <-otherResult:
			t.Fatal("publication released a waiter for an unrelated project")
		default:
		}
		valid, release := issuer.AcquireProof(key)
		if valid == nil || release == nil {
			t.Fatal("published proof did not supply an issuer lease")
		}
		defer release()
		if !valid() {
			t.Fatal("published issuer lease did not remain valid")
		}
		cancel()
		if <-otherResult {
			t.Fatal("cancelled unrelated waiter received a retry")
		}
	})
}

func workspaceGrossCatchupFixture(t *testing.T) (*BNBObservationWorker, bnbstore.GrossPilot) {
	t.Helper()
	pilot := bnbstore.GrossPilot{Project: "shop", Recipient: "0x" + strings.Repeat("a", 40), WorkspaceGeneration: 1}
	source := bnbsource.NewSharedGrossDirectVerifier(&bnbRefreshRPC{
		headUnix: time.Now().Unix(), fastRecipient: pilot.Recipient,
	})
	w := &BNBObservationWorker{
		source:          source,
		workspacePilots: map[string]bnbstore.GrossPilot{pilot.Project: pilot},
		workspaceProofs: make(map[string]bnbLiveGrossProof),
	}
	w.prepared.Store(true)
	return w, pilot
}

func grossCatchupProof(t *testing.T, w *BNBObservationWorker, p bnbstore.GrossPilot) bnbLiveGrossProof {
	t.Helper()
	bound, err := w.source.Bound(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	pin, err := w.source.CheckGrossDirectRecipient(t.Context(), bound, p.Recipient)
	if err != nil {
		t.Fatal(err)
	}
	return bnbLiveGrossProof{
		key:      bnbstore.GrossIssueKey{Project: p.Project, Recipient: p.Recipient},
		evidence: pin,
	}
}

func TestWorkspaceBNBGrossWaitFollowsCommittedCatchup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, pilot := workspaceGrossCatchupFixture(t)
		ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
		defer cancel()
		issuer := (&bnbRuntime{observer: w}).issuer("https://fixture.example.org", &pilot)
		capture := func() func(context.Context) bool {
			return issuer.CaptureProofRefresh(pilot.Project)
		}
		if issuer.CaptureProofRefresh("foreign") != nil {
			t.Fatal("issuer exposed another project's waiter")
		}
		first := w.beginGrossRefresh()
		early, delayed := capture(), capture()
		result := make(chan bool, 3)
		go func() { result <- early(ctx) }()
		synctest.Wait()

		time.Sleep(2 * time.Second)
		w.markGrossCatchup(t.Context())
		first()
		inPause := capture()
		go func() { result <- inPause(ctx) }()
		time.Sleep(500 * time.Millisecond)
		synctest.Wait()
		if len(result) != 0 {
			t.Fatal("bounded partial pass released an issuer during the scheduling pause")
		}

		second := w.beginGrossRefresh()
		defer second()
		// SQL can finish after the next pass has already started.
		go func() { result <- delayed(ctx) }()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if len(result) != 0 {
			t.Fatal("replacement pass released an issuer before certifying its scope")
		}
		w.publishGrossProof(grossCatchupProof(t, w, pilot))
		for range 3 {
			if !<-result {
				t.Fatal("fresh scoped publication did not allow a SQL recheck")
			}
		}
	})
}

func TestWorkspaceBNBGrossWaitDoesNotExtendDeadline(t *testing.T) {
	for _, mode := range []string{"deadline", "cancel", "terminal pass", "blocked next pass"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w, pilot := workspaceGrossCatchupFixture(t)
				start := time.Now()
				ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
				defer cancel()
				first := w.beginGrossRefresh()
				w.markGrossCatchup(t.Context())
				first()
				wait := w.captureGrossRefresh(pilot.Project, pilot.Recipient)
				result := make(chan bool, 1)
				go func() { result <- wait(ctx) }()
				synctest.Wait()
				if len(result) != 0 {
					t.Fatal("wait ended before cancellation, deadline or a terminal pass")
				}

				want := 9 * time.Second
				if mode != "deadline" {
					want = time.Second
					time.Sleep(want)
					switch mode {
					case "cancel":
						cancel()
					case "terminal pass":
						second := w.beginGrossRefresh()
						second()
					case "blocked next pass":
						w.clearGrossProof()
					}
				}
				if <-result || time.Since(start) != want {
					t.Fatalf("wait outcome at %s, wanted refusal at %s", time.Since(start), want)
				}
			})
		})
	}
}

func TestWorkspaceBNBGrossWaitRequiresContinuousCatchup(t *testing.T) {
	for _, middle := range []string{"partial", "terminal"} {
		t.Run(middle, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w, pilot := workspaceGrossCatchupFixture(t)
				scanCtx := t.Context()
				ctx, cancel := context.WithTimeout(scanCtx, 9*time.Second)
				defer cancel()
				first := w.beginGrossRefresh()
				during := w.captureGrossRefresh(pilot.Project, pilot.Recipient)
				w.markGrossCatchup(scanCtx)
				first()
				inPause := w.captureGrossRefresh(pilot.Project, pilot.Recipient)

				// The SQL attempt returns after B has completed and C has
				// already published. No waiter observed B in real time.
				second := w.beginGrossRefresh()
				if middle == "partial" {
					w.markGrossCatchup(scanCtx)
				}
				second()
				third := w.beginGrossRefresh()
				defer third()
				w.publishGrossProof(grossCatchupProof(t, w, pilot))
				for _, wait := range []func(context.Context) bool{during, inPause} {
					if wait(ctx) != (middle == "partial") {
						t.Fatalf("publication across a %s intermediate pass", middle)
					}
				}
			})
		})
	}
}

func TestWorkspaceBNBGrossWaitStopsWithScanLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w, pilot := workspaceGrossCatchupFixture(t)
		scanCtx, stopScan := context.WithCancel(t.Context())
		defer stopScan()
		ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
		defer cancel()
		first := w.beginGrossRefresh()
		w.markGrossCatchup(scanCtx)
		first()
		wait := w.captureGrossRefresh(pilot.Project, pilot.Recipient)
		result := make(chan bool, 1)
		go func() { result <- wait(ctx) }()
		synctest.Wait()
		if len(result) != 0 {
			t.Fatal("waiter did not join the live scan during its pause")
		}

		time.Sleep(250 * time.Millisecond)
		stoppedAt := time.Now()
		stopScan()
		if <-result || !time.Now().Equal(stoppedAt) || ctx.Err() != nil {
			t.Fatal("issuer did not stop waiting immediately on scan loop cancellation")
		}
		next := w.beginGrossRefresh()
		defer next()
		w.publishGrossProof(grossCatchupProof(t, w, pilot))
		if wait(ctx) {
			t.Fatal("canceled scan series resumed after a replacement publication")
		}
	})
}

func TestWorkspaceBNBGrossWaitRefusesForeignAndStaleProof(t *testing.T) {
	for _, mode := range []string{"foreign project", "stale proof"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w, pilot := workspaceGrossCatchupFixture(t)
				first := w.beginGrossRefresh()
				wait := w.captureGrossRefresh(pilot.Project, pilot.Recipient)
				w.markGrossCatchup(t.Context())
				first()
				second := w.beginGrossRefresh()
				p := grossCatchupProof(t, w, pilot)
				if mode == "foreign project" {
					p.key.Project = "another"
				}
				w.publishGrossProof(p)
				second()
				if mode == "stale proof" {
					time.Sleep(21 * time.Second)
				}
				if wait(t.Context()) {
					t.Fatal("replacement allowed a recheck without current evidence for the exact scope")
				}
			})
		})
	}
}

type bnbRefreshRPC struct {
	headUnix                     int64
	fastRecipient, slowRecipient string
	slowStarted, releaseSlow     chan struct{}
}

func (f *bnbRefreshRPC) Call(ctx context.Context, method string, args []any) (json.RawMessage, error) {
	headHash := "0x" + strings.Repeat("1", 64)
	switch method {
	case "eth_chainId":
		return json.RawMessage(`"0x38"`), nil
	case "eth_getBlockByNumber":
		if len(args) == 2 && (args[0] == "finalized" || args[0] == "0x64") && args[1] == false {
			return json.Marshal(map[string]string{
				"number": "0x64", "hash": headHash, "parentHash": "0x" + strings.Repeat("2", 64),
				"timestamp": fmt.Sprintf("0x%x", f.headUnix),
			})
		}
	case "eth_getCode":
		if len(args) != 2 {
			break
		}
		at, ok := args[1].(map[string]any)
		if !ok || at["requireCanonical"] != true || at["blockHash"] != headHash {
			break
		}
		switch args[0] {
		case f.fastRecipient:
			return json.RawMessage(`"0x"`), nil
		case f.slowRecipient:
			close(f.slowStarted)
			select {
			case <-f.releaseSlow:
			case <-ctx.Done():
			}
			return nil, bnbsource.ErrUnavailable
		}
	}
	return nil, bnbsource.ErrEvidence
}
