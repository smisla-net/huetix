package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

// A shared four-attempt synthetic burst window. Four calls are precisely one
// stock cold proof at the current anchor (chain, finalized, header, receipt).
// This intentionally models no optional headroom, not a real provider quota.
type usdcPreviewBudget struct {
	overlap                 *usdcOverlapWindow
	reads, optional, denied atomic.Int32
	started, release        chan struct{}
}

func (b *usdcPreviewBudget) serve(world *usdcRuntimeWorld, w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 32769))
	var q struct {
		Method string
		Params []json.RawMessage
	}
	if err != nil || len(raw) > 32768 || json.Unmarshal(raw, &q) != nil {
		w.WriteHeader(400)
		return
	}
	if o := b.overlap; o != nil {
		r.Body = io.NopCloser(bytes.NewReader(raw))
		o.serve(world, w, r, q.Method, q.Params)
		return
	}
	count := b.reads.Add(1)
	if q.Method == "eth_getBlockByNumber" && len(q.Params) == 2 && string(q.Params[0]) == `"latest"` {
		if b.optional.Add(1) == 1 {
			close(b.started)
		}
		// Keep this optional request in flight while settlement runs.
		select {
		case <-b.release:
		case <-r.Context().Done():
			return
		}
	}
	if count > 4 {
		b.denied.Add(1)
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(429)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	world.serve(w, r)
}

func TestDisposableUSDCPreviewSettlementBudget(t *testing.T) {
	testDisposableUSDCMountedDelivery(t, nil, false, deliverLegacyEnrollmentFixtures, usdcPreviewSyntheticBudget)
}

func exerciseUSDCPreviewSettlementBudget(t *testing.T, ctx context.Context, r *usdcRuntime, world *usdcRuntimeWorld,
	burst *atomic.Pointer[usdcPreviewBudget], addr string, issue func(int) (string, string), info func(string) map[string]any, control string) {
	t.Helper()
	consumer := usdcstore.Consumer{DB: r.db, Fence: r.fence}
	var results []time.Duration
	for window := 0; window < 3; window++ {
		if window == 2 {
			// A second ON window beyond the ordinary 8 s optional cadence.
			if !usdcSleep(ctx, 8100*time.Millisecond) {
				t.Fatal(ctx.Err())
			}
		}
		if _, err := r.observation.Step(ctx); err != nil {
			t.Fatal("refresh finalized proof", err)
		}
		trade, raw := issue(window)
		b := &usdcPreviewBudget{started: make(chan struct{}), release: make(chan struct{})}
		h := uint64(102 + window)
		stamp := max(world.now+1, uint64(time.Now().Unix()))
		world.setTimed(h, addr, raw, stamp)
		if moved, err := r.observation.Step(ctx); err != nil || !moved {
			t.Fatal("stage real pending", moved, err)
		}
		pending, err := r.pending(ctx, "")
		if err != nil || len(pending) != 1 {
			t.Fatal("expected one durable obligation", pending, err)
		}
		// Simulate an evicted/restarted in-memory proof, without removing any
		// durable data. Settlement now really requires the RPC quota.
		r.fence.Forget(pending[0].key)
		if !r.previewCaughtUp(ctx) {
			t.Fatal("cursor catch-up guard alone must see ready")
		}
		burst.Store(b)
		if window == 1 {
			r.enablePreview()
		}
		preview := make(chan error, 1)
		skipped := true
		if r.preview != nil {
			go func() { preview <- r.previewPass(ctx) }()
			select {
			case err := <-preview:
				if err != nil {
					t.Fatal(err)
				}
			case <-b.started:
				skipped = false
			case <-ctx.Done():
				close(b.release)
				t.Fatal(ctx.Err())
			}
		}
		start := time.Now()
		_, cooldown, err := r.settleBatch(ctx, consumer, "", 4)
		elapsed := time.Since(start)
		close(b.release)
		if !skipped {
			<-preview
		}
		burst.Store(nil)
		results = append(results, elapsed)
		status := info(trade)["status"]
		if err != nil || !cooldown.IsZero() || status != float64(2) || b.reads.Load() != 4 ||
			b.optional.Load() != 0 || b.denied.Load() != 0 || elapsed > time.Second {
			t.Fatalf("window=%d preview=%t: settlement=%s status=%v calls=%d optional=%d 429=%d cooldown=%v err=%v",
				window, r.preview != nil, elapsed, status, b.reads.Load(), b.optional.Load(), b.denied.Load(), !cooldown.IsZero(), err)
		}
		if info(control)["status"] != float64(1) {
			t.Fatal("other tenant credited")
		}
	}
	var aEffects, outbox int
	if err := r.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects),
	 (SELECT count(*) FROM huetix_m0.callback_outbox)`).Scan(&aEffects, &outbox); err != nil || aEffects != 3 || outbox != 3 {
		t.Fatal("wrong effect/outbox totals", aEffects, outbox, err)
	}
	t.Logf("restricted local provider: [OFF ON ON] cold settlement %v, 4 RPC and zero 429 in every window, no optional RPC while pending; A=3 effects/outbox, B=0", results)
	// Retain eligibility after the protected activity; optional work remains
	// available (this read is advisory, not an additional payment).
	before := world.totalReads.Load()
	if err := r.previewPass(ctx); err != nil || world.totalReads.Load()-before != 1 {
		t.Fatal("healthy idle preview did not reopen", world.totalReads.Load()-before, err)
	}
	for i, mode := range []string{"off", "reserved", "shared", "throttled"} {
		exerciseUSDCArrivalAfterPreview(t, ctx, r, world, burst, addr, issue, info, control, 3+i, mode)
	}
}

func usdcPreviewBudgetInvoice(invoice map[string]any) (string, string) {
	trade, _ := invoice["trade_id"].(string)
	raw, _ := invoice["amount_raw"].(string)
	return trade, raw
}

func usdcBudgetExternal(i int) string { return fmt.Sprintf("isolated-preview-budget-%d", i) }

// Discovery is complete before this narrow budget counts cold settlement
// RPCs. The already admitted optional start counts. One case additionally
// throttles the first financial attempt, while the optional response is held.
type usdcOverlapWindow struct {
	reserved, forceFirstFinancial429                     bool
	starts, hint, financial, hintDenied, financialDenied atomic.Int32
	latest, releaseLatest, chain, releaseChain, nextHint chan struct{}
}

func (o *usdcOverlapWindow) serve(world *usdcRuntimeWorld, w http.ResponseWriter, r *http.Request, method string, params []json.RawMessage) {
	// After durable discovery, cold proof uses chain/finalized/header/receipt
	// only. A held optional getLogs never returns a result here, so none of
	// the later positive-preview verification methods can be misclassified.
	latest := method == "eth_getBlockByNumber" && len(params) == 2 && string(params[0]) == `"latest"`
	logs := method == "eth_getLogs"
	optional := latest || logs
	n := o.starts.Add(1)
	deny := n > 5
	if optional {
		index := o.hint.Add(1)
		if o.reserved {
			deny = index > 1
		}
		if latest && index == 1 {
			close(o.latest)
			select {
			case <-o.releaseLatest:
			case <-r.Context().Done():
				return
			}
		}
		if logs && index == 2 {
			close(o.nextHint)
		}
	} else {
		index := o.financial.Add(1)
		if o.reserved {
			deny = index > 4
		}
		if o.forceFirstFinancial429 && index == 1 {
			deny = true
		}
		if index == 1 && method == "eth_chainId" {
			close(o.chain)
			select {
			case <-o.releaseChain:
			case <-r.Context().Done():
				return
			}
		}
	}
	if deny {
		if optional {
			o.hintDenied.Add(1)
		} else {
			o.financialDenied.Add(1)
		}
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	if logs {
		// A slow admitted optional read consumed its slot as soon as it
		// reached the provider, even if the caller later abandons the hint.
		<-r.Context().Done()
		return
	}
	world.serve(w, r)
}

func exerciseUSDCArrivalAfterPreview(t *testing.T, parent context.Context, r *usdcRuntime, world *usdcRuntimeWorld,
	burst *atomic.Pointer[usdcPreviewBudget], addr string, issue func(int) (string, string), info func(string) map[string]any,
	control string, i int, mode string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	previewCtx, stopHint := context.WithCancel(ctx)
	defer stopHint()
	throttled := mode == "throttled"
	b := &usdcOverlapWindow{reserved: mode == "reserved", forceFirstFinancial429: throttled,
		latest: make(chan struct{}), releaseLatest: make(chan struct{}),
		chain: make(chan struct{}), releaseChain: make(chan struct{}), nextHint: make(chan struct{})}
	window := &usdcPreviewBudget{overlap: b}
	defer burst.Store(nil)
	if _, err := r.observation.Step(ctx); err != nil {
		t.Fatal(mode, err)
	}
	trade, raw := issue(i)
	pdone := make(chan struct{})
	if mode != "off" {
		r.enablePreview() // fresh optional cache; do not shorten its normal cooldown
		burst.Store(window)
		go func() { defer close(pdone); _ = r.previewPass(previewCtx) }()
		select {
		case <-b.latest:
		case <-pdone:
			t.Fatal(mode, "not admitted")
		case <-ctx.Done():
			t.Fatal(mode, ctx.Err())
		}
	} else {
		r.preview = nil
		close(pdone)
	}

	// The already-entered latest handler retains its original window. Stage
	// the newly arriving transfer via the stock scanner, outside the budget
	// for this *cold proof* measurement; no inbox/settlement rows are seeded.
	burst.Store(nil)
	world.setTimed(uint64(102+i), addr, raw, uint64(time.Now().Unix()+1))
	if moved, err := r.observation.Step(ctx); err != nil || !moved {
		t.Fatal(mode, "discovery", moved, err)
	}
	p, err := r.pending(ctx, "")
	if err != nil || len(p) != 1 {
		t.Fatal(mode, "pending", len(p), err)
	}
	r.fence.Forget(p[0].key)
	burst.Store(window)
	consumer := usdcstore.Consumer{DB: r.db, Fence: r.fence}
	type result struct {
		cool time.Time
		err  error
	}
	done := make(chan result, 1)
	go func() { _, cool, err := r.settleBatch(ctx, consumer, "", 4); done <- result{cool, err} }()
	select {
	case <-b.chain:
	case res := <-done:
		t.Fatal(mode, "cold proof did not start", res)
	case <-ctx.Done():
		t.Fatal(mode, ctx.Err())
	}
	var res result
	if throttled {
		// Let the 429 finish cold proof, releasing the local financial
		// priority scope before latest returns. Only the client cooldown
		// can now stop the optional next wire request.
		close(b.releaseChain)
		select {
		case res = <-done:
		case <-ctx.Done():
			t.Fatal(mode, ctx.Err())
		}
	}
	close(b.releaseLatest)
	select {
	case <-b.nextHint:
		t.Fatal(mode, "an extra optional RPC reached the source")
	case <-pdone:
	case <-ctx.Done():
		t.Fatal(mode, ctx.Err())
	}
	if !throttled {
		close(b.releaseChain)
		select {
		case res = <-done:
		case <-ctx.Done():
			t.Fatal(mode, ctx.Err())
		}
	}
	burst.Store(nil)
	f, h, fd, hd := b.financial.Load(), b.hint.Load(), b.financialDenied.Load(), b.hintDenied.Load()
	status := info(trade)["status"]
	wantHint := int32(1)
	if mode == "off" {
		wantHint = 0
	}
	if throttled {
		if res.err != nil || !res.cool.After(time.Now()) || f != 1 || h != 1 || fd != 1 || hd != 0 ||
			status != float64(1) || info(control)["status"] != float64(1) {
			t.Fatalf("429 must retain both waiting orders: financial=%d hint=%d denied=%d/%d status=%v cooldown=%t err=%v",
				f, h, fd, hd, status, !res.cool.IsZero(), res.err)
		}
		// Resume the ordinary cold settlement after its reported wait.
		// No change to the saved order, cursor, provider selector or clock.
		if !usdcSleep(ctx, time.Until(res.cool)) {
			t.Fatal(mode, ctx.Err())
		}
		before := world.totalReads.Load()
		_, cool, err := r.settleBatch(ctx, consumer, "", 4)
		if err != nil || !cool.IsZero() || world.totalReads.Load()-before != 4 || info(trade)["status"] != float64(2) {
			t.Fatal(mode, "cold settlement did not resume exactly once after Retry-After", err)
		}
	} else if res.err != nil || !res.cool.IsZero() || f != 4 || h != wantHint || fd != 0 || hd != 0 || status != float64(2) {
		t.Fatalf("%s: first pass financial=%d hint=%d denied(fin/hint)=%d/%d status=%v cooldown=%t err=%v",
			mode, f, h, fd, hd, status, !res.cool.IsZero(), res.err)
	}
	var effects, frozen, foreign int
	counts := func() []byte {
		var body []byte
		err := r.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM huetix_m0.payment_effects WHERE trade_id=$1),
		(SELECT count(*) FROM huetix_m0.callback_outbox WHERE trade_id=$1), (SELECT signed_body FROM huetix_m0.callback_outbox WHERE trade_id=$1),
		(SELECT count(*) FROM huetix_m0.payment_effects WHERE trade_id=$2)+(SELECT count(*) FROM huetix_m0.callback_outbox WHERE trade_id=$2)`, trade, control).Scan(&effects, &frozen, &body, &foreign)
		if err != nil || effects != 1 || frozen != 1 || len(body) == 0 || foreign != 0 {
			t.Fatal(mode, "effects/outbox/foreign", effects, frozen, foreign, err)
		}
		return body
	}
	body := counts()
	if _, _, err := r.settleBatch(ctx, consumer, "", 4); err != nil {
		t.Fatal(mode, err)
	}
	if !bytes.Equal(body, counts()) || info(trade)["status"] != float64(2) || info(control)["status"] != float64(1) {
		t.Fatal(mode, "unstable status or frozen outbox")
	}
	t.Logf("late debt %s: first pass financial=%d preview=%d HTTP429(financial/preview)=%d/%d first_status=%v; final A paid, exactly one effect/frozen outbox, B zero", mode, f, h, fd, hd, status)
}

// Exercise a real enrollment-anchor request canceled while its first HTTP
// attempt is in flight. No other active scope may be accidentally released.
func TestUSDCPreviewAnchorCancellation(t *testing.T) {
	world := usdcRuntimeWorld{head: 100, now: uint64(time.Now().Unix())}
	entered := make(chan struct{})
	var starts atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if starts.Add(1) == 1 {
			close(entered)
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
			return
		}
		world.serve(w, r)
	}))
	defer s.Close()
	source, err := scanner.NewHTTP(s.URL, 512)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	r := &usdcRuntime{source: source}
	r.enablePreview()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	anchorCtx, stop := context.WithCancel(ctx)
	defer stop()
	endOther := source.USDCFinancialScope()
	done := make(chan error, 1)
	go func() { _, err := r.anchor(anchorCtx); done <- err }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	addr := "0x" + strings.Repeat("a", 40)
	stamp := time.Now().UTC().Truncate(time.Second)
	cs := []scanner.ConfirmationCandidate{{TradeID: "fixture-priority", Recipient: addr, RawAmount: "123", StartHeight: 101, CreatedAt: stamp.Add(-time.Second), ExpiresAt: stamp.Add(time.Minute)}}
	check := func(want int32) {
		t.Helper()
		// Each independent advisory cache starts eligible without waiting 8s.
		// They share exactly the same client/active financial scopes.
		lane := scanner.NewUSDCConfirmationLane(source, func([]string) scanner.Status { return scanner.Status{Cursor: 100, Finalized: 100, LastCheck: stamp} })
		if err := lane.Observe(ctx, cs); err != nil || starts.Load() != want || lane.IsConfirming(cs[0]) {
			t.Fatal("advisory admission after cancellation", starts.Load(), want, err)
		}
	}
	check(1)
	stop()
	select {
	case e := <-done:
		if e == nil {
			t.Fatal("anchor succeeded after cancellation")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	check(1)
	endOther()
	check(2)
}
