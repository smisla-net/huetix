package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type preconfirmFixture struct {
	worker                                                            *Worker
	calls, receipts                                                   atomic.Int32
	rate, reorg, missing, unavailable, wrongChain, laterAtLowerHeight atomic.Bool
	rpcRate                                                           atomic.Bool
	slowFinalized                                                     atomic.Bool
	entered, resume                                                   chan struct{}
	at                                                                time.Time
	finalized, tip, inclusion                                         uint64
	brokenParentHeight                                                uint64
	providerFinalized                                                 uint64
	contract, returnedContract                                        string
	omitParent                                                        bool
}

func newPreconfirmFixture(t *testing.T) *preconfirmFixture {
	t.Helper()
	return newPreconfirmChainFixture(t, 100, 102, 102, 0, false)
}

func newPreconfirmChainFixture(t *testing.T, finalized, tip, inclusion, brokenParentHeight uint64, omitParent bool) *preconfirmFixture {
	t.Helper()
	return newScopedPreconfirmFixture(t, USDT, finalized, tip, inclusion, brokenParentHeight, omitParent)
}

func newScopedPreconfirmFixture(t *testing.T, contract string, finalized, tip, inclusion, brokenParentHeight uint64, omitParent bool) *preconfirmFixture {
	t.Helper()
	p := &preconfirmFixture{providerFinalized: finalized, contract: contract, returnedContract: contract,
		at: time.Now().UTC().Truncate(time.Second), finalized: finalized, tip: tip, inclusion: inclusion,
		brokenParentHeight: brokenParentHeight, omitParent: omitParent,
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.calls.Add(1)
		var req struct {
			Method string
			Params []json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("bad fixture request: %v", err)
			w.WriteHeader(400)
			return
		}
		if p.unavailable.Load() {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(503)
			return
		}
		if p.rate.Load() {
			w.Header().Set("Retry-After", "90")
			w.WriteHeader(429)
			return
		}
		if p.rpcRate.Load() {
			w.Header().Set("Retry-After", "90")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1,
				"error": map[string]any{"code": -32029, "message": "quota"}})
			return
		}
		var out any
		switch req.Method {
		case "eth_chainId":
			if p.wrongChain.Load() {
				out = "0x01"
			} else {
				out = "0x38"
			}
		case "eth_getBlockByNumber":
			height, clock := p.tip, p.at
			var tag string
			if err := json.Unmarshal(req.Params[0], &tag); err != nil {
				t.Errorf("invalid block tag: %v", err)
				w.WriteHeader(400)
				return
			}
			if tag == "finalized" {
				if p.slowFinalized.Load() {
					time.Sleep(2 * time.Second)
				}
				height = p.providerFinalized
			} else if tag != "latest" {
				var err error
				height, err = quantity(tag)
				if err != nil || height <= p.finalized || height > p.tip {
					t.Errorf("unexpected header height: %q", tag)
					w.WriteHeader(400)
					return
				}
			}
			if height == 101 && p.laterAtLowerHeight.Load() {
				clock = clock.Add(time.Second)
			}
			hash, parentHash := hd(height).Hash, hd(height-1).Hash
			if tag != "latest" && p.reorg.Load() {
				hash = hd(1102).Hash
			}
			if height == p.brokenParentHeight {
				parentHash = hd(1101).Hash
			}
			header := map[string]string{"number": hexQ(height), "hash": hash, "timestamp": hexQ(uint64(clock.Unix()))}
			if !p.omitParent {
				header["parentHash"] = parentHash
			}
			out = header
		case "eth_getLogs":
			if p.entered != nil {
				close(p.entered)
				<-p.resume
			}
			var filter struct {
				FromBlock, ToBlock, Address string
				Topics                      []any
			}
			if err := json.Unmarshal(req.Params[0], &filter); err != nil || filter.FromBlock != hexQ(max(p.finalized+1, p.tip-confirmationWindow+1)) || filter.ToBlock != hexQ(p.tip) || filter.Address != p.contract || len(filter.Topics) != 3 || filter.Topics[0] != Transfer || filter.Topics[1] != nil {
				t.Errorf("wrong bounded filter: %+v: %v", filter, err)
			}
			h := p.inclusion
			if p.laterAtLowerHeight.Load() {
				h = 101
			}
			lg := logAt(h, 8, a)
			lg.Address = p.returnedContract
			out = []Log{lg}
		case "eth_getTransactionReceipt":
			p.receipts.Add(1)
			h := p.inclusion
			if p.laterAtLowerHeight.Load() {
				h = 101
			}
			lg := logAt(h, 8, a)
			lg.Address = p.returnedContract
			if p.missing.Load() {
				lg.Data = fmt.Sprintf("0x%064x", 124)
			}
			out = Receipt{Tx: txh, BlockHash: lg.BlockHash, Number: lg.Number, TxIndex: "0x2", Status: "0x1", Logs: []Log{lg}}
		default:
			t.Errorf("unexpected provisional RPC: %s", req.Method)
			w.WriteHeader(400)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": out})
	}))
	t.Cleanup(s.Close)
	h, err := NewHTTP(s.URL, 1000)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	p.worker = &Worker{source: h}
	p.healthy(finalized, finalized)
	return p
}
func (p *preconfirmFixture) healthy(finalized, cursor uint64) {
	p.worker.mu.Lock()
	defer p.worker.mu.Unlock()
	p.worker.status = Status{Finalized: finalized, Cursor: cursor, LastCheck: time.Now()}
}
func (p *preconfirmFixture) invoice() ConfirmationCandidate {
	return ConfirmationCandidate{TradeID: "fixture-order", Recipient: a, RawAmount: "123", StartHeight: 101, CreatedAt: p.at.Add(-time.Second), ExpiresAt: p.at.Add(time.Minute)}
}
func (p *preconfirmFixture) due() {
	p.worker.confirmations.mu.Lock()
	defer p.worker.confirmations.mu.Unlock()
	p.worker.confirmations.next = time.Time{}
}

func TestWorkspacePreviewSurvivesSlowFinalizedRead(t *testing.T) {
	p := newPreconfirmFixture(t)
	w, invoice, ctx := p.worker, p.invoice(), t.Context()
	w.cfg.Poll = 2 * time.Second
	w.previewWake = make(chan struct{}, 1)
	w.status.LastPassOK = true
	if d := w.pollDelay(true, nil, w.Status()); d != WorkspaceTokenPoll {
		t.Fatalf("idle interval = %v", d)
	}
	if err := w.ObserveConfirming(ctx, []ConfirmationCandidate{invoice}); err != nil || !w.IsConfirming(invoice) {
		t.Fatal("missing validated confirmation", err)
	}
	select {
	case <-w.previewWake:
	default:
		t.Fatal("new candidate did not notify the idle scanner")
	}
	if d := w.pollDelay(true, nil, w.Status()); d != w.cfg.Poll {
		t.Fatalf("active confirmation interval = %v", d)
	}
	w.waitForPoll(ctx, true, nil, w.Status())
	p.slowFinalized.Store(true)
	head, err := w.source.Finalized(ctx)
	if err != nil || head.Height != p.finalized || !w.IsConfirming(invoice) {
		t.Fatal("confirmation vanished during the successful finalized read", err)
	}
	p.healthy(head.Height, head.Height)
	if !w.IsConfirming(invoice) {
		t.Fatal("a still unfinalized transfer disappeared after refresh")
	}
	p.healthy(p.inclusion, p.inclusion)
	if w.IsConfirming(invoice) {
		t.Fatal("provisional hint survived finality")
	}
}

func TestVisibleOnlyForExactUnfinalizedInvoice(t *testing.T) {
	p := newPreconfirmFixture(t)
	w := p.worker
	k := p.invoice()
	ctx := context.Background()
	if err := w.ObserveConfirming(ctx, []ConfirmationCandidate{k}); err != nil || !w.IsConfirming(k) {
		t.Fatal("validated transfer was not visible", err)
	}
	if p.calls.Load() != 5 || p.receipts.Load() != 1 {
		t.Fatal("bounded RPC count", p.calls.Load(), p.receipts.Load())
	}
	for _, m := range []func(*ConfirmationCandidate){
		func(c *ConfirmationCandidate) { c.TradeID = "not-same-buyer-order" }, func(c *ConfirmationCandidate) { c.Recipient = b },
		func(c *ConfirmationCandidate) { c.RawAmount = "124" }, func(c *ConfirmationCandidate) { c.StartHeight = 103 },
		func(c *ConfirmationCandidate) { c.CreatedAt = c.CreatedAt.Add(-time.Second) }, func(c *ConfirmationCandidate) { c.LegacyWholeSecond = true },
	} {
		foreign := k
		m(&foreign)
		if w.IsConfirming(foreign) {
			t.Fatal("confirmation crossed the immutable order facts", foreign)
		}
	}
	for i := 0; i < 30; i++ {
		if !w.IsConfirming(k) {
			t.Fatal("buyer lookup lost the cached hint")
		}
		if err := w.ObserveConfirming(ctx, []ConfirmationCandidate{k}); err != nil {
			t.Fatal(err)
		}
	}
	if p.calls.Load() != 5 {
		t.Fatal("browser/read amplification", p.calls.Load())
	}
	p.healthy(102, 102)
	if w.IsConfirming(k) {
		t.Fatal("finalized transfer cannot still wait for network")
	}
	if err := w.ObserveConfirming(ctx, nil); err != nil || p.calls.Load() != 5 {
		t.Fatal("idle pass used RPC", err)
	}
}
func TestConfirmationConservativeFailures(t *testing.T) {
	for _, mode := range []string{"429", "reorg", "invalid receipt", "two overlapping orders", "wrong raw", "expired", "known gap", "catching up"} {
		t.Run(mode, func(t *testing.T) {
			p := newPreconfirmFixture(t)
			w := p.worker
			k := p.invoice()
			keys := []ConfirmationCandidate{k}
			wantCalls := 5
			switch mode {
			case "429":
				p.rate.Store(true)
				wantCalls = 1
			case "reorg":
				p.reorg.Store(true)
			case "invalid receipt":
				p.missing.Store(true)
				wantCalls = 4
			case "two overlapping orders":
				x := k
				x.TradeID += "-2"
				x.CreatedAt = x.CreatedAt.Add(-time.Second)
				keys = append(keys, x)
			case "wrong raw":
				keys[0].RawAmount = "124"
				wantCalls = 2
			case "expired":
				keys[0].CreatedAt = k.CreatedAt.Add(-time.Minute)
				keys[0].ExpiresAt = p.at.Add(-time.Second)
				wantCalls = 0
			case "catching up":
				p.healthy(100, 90)
				wantCalls = 0
			case "known gap":
				w.status.GapReason = "unavailable interval"
				wantCalls = 0
			}
			err := w.ObserveConfirming(context.Background(), keys)
			if mode == "429" && !errors.Is(err, ErrUnavailable) {
				t.Fatal("status 429 not propagated", err)
			}
			if mode == "reorg" && !errors.Is(err, ErrInvalid) {
				t.Fatal("contradictory numeric header not rejected", err)
			}
			for _, x := range keys {
				if w.IsConfirming(x) {
					t.Fatal("false positive", mode)
				}
			}
			if p.calls.Load() != int32(wantCalls) {
				t.Fatal(mode, "unexpected calls", p.calls.Load(), wantCalls)
			}
			if mode == "429" {
				if remaining := time.Until(w.confirmations.cooldown); remaining < 89*time.Second {
					t.Fatal("rate Retry-After shortened", remaining)
				}
				w.ClearConfirmations()
				p.due()
				if err := w.ObserveConfirming(context.Background(), keys); err != nil || p.calls.Load() != 1 {
					t.Fatal("retry/cooldown amplified quota error", p.calls.Load(), err)
				}
			}
		})
	}
}

func TestCachedSignalExpiresAndClearsOnNewHazard(t *testing.T) {
	p := newPreconfirmFixture(t)
	w := p.worker
	k := p.invoice()
	ctx := context.Background()
	if err := w.ObserveConfirming(ctx, []ConfirmationCandidate{k}); err != nil || !w.IsConfirming(k) {
		t.Fatal("missing fixture confirmation", err)
	}
	p.due()
	p.reorg.Store(true)
	if err := w.ObserveConfirming(ctx, []ConfirmationCandidate{k}); !errors.Is(err, ErrInvalid) || w.IsConfirming(k) {
		t.Fatal("reorg did not retract a published hint", err)
	}
	p.reorg.Store(false)
	c := &w.confirmations
	c.mu.Lock()
	c.cooldown = time.Time{}
	c.mu.Unlock()
	p.due()
	if err := w.ObserveConfirming(ctx, []ConfirmationCandidate{k}); err != nil || !w.IsConfirming(k) {
		t.Fatal("clean recovery", err)
	}
	c.mu.Lock()
	c.checked = time.Now().Add(-confirmationLifetime - time.Second)
	c.mu.Unlock()
	if w.IsConfirming(k) {
		t.Fatal("hint outlived its checked snapshot")
	}
}

func TestLegacyConfirmationWholeSecond(t *testing.T) {
	min := time.Unix(1700000000, 0).UTC()
	ev := Event{Recipient: a, RawAmount: "123", BlockHeight: 101, BlockTime: uint64(min.Unix())}
	k := ConfirmationCandidate{TradeID: "legacy", Recipient: a, RawAmount: "123", StartHeight: 101, CreatedAt: min, ExpiresAt: min.Add(time.Second), LegacyWholeSecond: true}
	if !sameInvoiceEvent(k, ev) {
		t.Fatal("full legacy second not accepted")
	}
	k.ExpiresAt = min.Add(999 * time.Millisecond)
	if sameInvoiceEvent(k, ev) {
		t.Fatal("legacy fractional expiry made a claim")
	}
	k.ExpiresAt = min.Add(2 * time.Second)
	k.CreatedAt = min.Add(time.Nanosecond)
	if sameInvoiceEvent(k, ev) {
		t.Fatal("legacy fractional start made a claim")
	}
	k.Recipient = "0x" + strings.Repeat("A", 40)
	if _, ok := keyForConfirmation(k); ok {
		t.Fatal("noncanonical candidate accepted")
	}
}

func TestClearWinsOverInFlightRead(t *testing.T) {
	p := newPreconfirmFixture(t)
	w := p.worker
	k := p.invoice()
	p.entered, p.resume = make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- w.ObserveConfirming(context.Background(), []ConfirmationCandidate{k}) }()
	select {
	case <-p.entered:
		w.ClearConfirmations()
		close(p.resume)
	case <-time.After(2 * time.Second):
		close(p.resume)
		t.Fatal("local fixture never entered filtered logs")
	}
	if err := <-done; err != nil || w.IsConfirming(k) {
		t.Fatal("stale in-flight evidence resurrected cache", err)
	}
}

func TestConfirmationRetryDates(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"-1", 0}, {"0", 0}, {"30", 30 * time.Second}, {"18446744073709551615", 24 * time.Hour},
		{now.Add(180 * time.Second).Format(http.TimeFormat), 180 * time.Second},
		{now.Add(-180 * time.Second).Format(http.TimeFormat), 0},
	} {
		if got := retryWait(tc.value, now); got != tc.want {
			t.Fatal(tc, got)
		}
	}
}

func TestCadenceSurvivesEmptyUnhealthyAndClear(t *testing.T) {
	p := newPreconfirmFixture(t)
	w := p.worker
	k := p.invoice()
	ctx := context.Background()
	if err := w.ObserveConfirming(ctx, []ConfirmationCandidate{k}); err != nil || !w.IsConfirming(k) {
		t.Fatal("initial observation", err)
	}
	before := p.calls.Load()
	for i := 0; i < 10; i++ {
		if err := w.ObserveConfirming(ctx, nil); err != nil {
			t.Fatal(err)
		}
		p.healthy(100, 90)
		if err := w.ObserveConfirming(ctx, []ConfirmationCandidate{k}); err != nil {
			t.Fatal(err)
		}
		p.healthy(100, 100)
		w.ClearConfirmations()
		if err := w.ObserveConfirming(ctx, []ConfirmationCandidate{k}); err != nil || w.IsConfirming(k) {
			t.Fatal("cached hint was restored before the next poll", err)
		}
	}
	if got := p.calls.Load(); got != before {
		t.Fatal("active toggling bypassed cadence", got, before)
	}
}

func TestCandidateReconciliationPrecedesThrottle(t *testing.T) {
	for _, label := range []string{"removed", "new overlap"} {
		t.Run(label, func(t *testing.T) {
			p := newPreconfirmFixture(t)
			w := p.worker
			k := p.invoice()
			ctx := context.Background()
			// C remains active, so clearing an empty cohort alone cannot pass.
			c := k
			c.TradeID = "order-c"
			c.Recipient = b
			if err := w.ObserveConfirming(ctx, []ConfirmationCandidate{k, c}); err != nil || !w.IsConfirming(k) {
				t.Fatal("initial observation", err)
			}
			before := p.calls.Load()
			active := []ConfirmationCandidate{c}
			if label == "new overlap" {
				overlap := k
				overlap.TradeID = "overlap"
				overlap.CreatedAt = overlap.CreatedAt.Add(-time.Second)
				active = append(active, k, overlap)
			}
			if err := w.ObserveConfirming(ctx, active); err != nil || w.IsConfirming(k) {
				t.Fatal("stale candidate kept a positive hint", err)
			}
			if got := p.calls.Load(); got != before {
				t.Fatal("reconciliation used RPC", got, before)
			}
		})
	}
}

func TestReconcileFencesInFlightPositive(t *testing.T) {
	p := newPreconfirmFixture(t)
	w := p.worker
	k := p.invoice()
	ctx := context.Background()
	p.entered, p.resume = make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- w.ObserveConfirming(ctx, []ConfirmationCandidate{k}) }()
	select {
	case <-p.entered:
		other := k
		other.TradeID = "other"
		other.Recipient = b
		err := w.ObserveConfirming(ctx, []ConfirmationCandidate{other})
		close(p.resume)
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		close(p.resume)
		t.Fatal("local fixture never entered filtered logs")
	}
	if err := <-done; err != nil || w.IsConfirming(k) {
		t.Fatal("superseded candidate was published", err)
	}
	if p.calls.Load() != 5 {
		t.Fatal("candidate replacement started another pass", p.calls.Load())
	}
}

func Test503HonorsRetryAfter(t *testing.T) {
	p := newPreconfirmFixture(t)
	p.unavailable.Store(true)
	if err := p.worker.ObserveConfirming(context.Background(), []ConfirmationCandidate{p.invoice()}); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if remaining := time.Until(p.worker.confirmations.cooldown); remaining < 119*time.Second || p.calls.Load() != 1 {
		t.Fatal("503 retry window", remaining, p.calls.Load())
	}
}

func TestPotentialMatchDoesNotTrustPriorChainStatus(t *testing.T) {
	p := newPreconfirmFixture(t)
	p.wrongChain.Store(true)
	w := p.worker
	k := p.invoice()
	if err := w.ObserveConfirming(context.Background(), []ConfirmationCandidate{k}); !errors.Is(err, ErrInvalid) || w.IsConfirming(k) {
		t.Fatal("non-BSC RPC produced a hint", err)
	}
	if p.calls.Load() != 3 || p.receipts.Load() != 0 {
		t.Fatal("wrong network must stop before receipt", p.calls.Load(), p.receipts.Load())
	}
}

func TestContradictoryInclusionTimestamp(t *testing.T) {
	p := newPreconfirmFixture(t)
	p.laterAtLowerHeight.Store(true)
	w := p.worker
	k := p.invoice()
	if err := w.ObserveConfirming(context.Background(), []ConfirmationCandidate{k}); !errors.Is(err, ErrInvalid) || w.IsConfirming(k) {
		t.Fatal("impossible inclusion timestamp shown", err)
	}
	if p.calls.Load() != 5 || p.receipts.Load() != 1 {
		t.Fatal("expected mismatched ancestor and receipt reads", p.calls.Load(), p.receipts.Load())
	}
}

func TestConfirmationRequiresAncestryWithinRequestBudget(t *testing.T) {
	for _, tc := range []struct {
		name                               string
		tip, inclusion, brokenParentHeight uint64
		omitParent, confirming             bool
		err                                error
		calls                              int32
	}{
		{name: "adjacent", tip: 102, inclusion: 101, confirming: true, calls: 6},
		{name: "full budget", tip: 104, inclusion: 101, confirming: true, calls: 8},
		{name: "mixed fork", tip: 102, inclusion: 101, brokenParentHeight: 102, err: ErrInvalid, calls: 5},
		{name: "broken intermediate", tip: 104, inclusion: 101, brokenParentHeight: 103, err: ErrInvalid, calls: 7},
		{name: "missing parent", tip: 102, inclusion: 101, omitParent: true, err: ErrInvalid, calls: 5},
		{name: "over budget", tip: 105, inclusion: 101, calls: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPreconfirmChainFixture(t, 100, tc.tip, tc.inclusion, tc.brokenParentHeight, tc.omitParent)
			k := p.invoice()
			if err := p.worker.ObserveConfirming(context.Background(), []ConfirmationCandidate{k}); !errors.Is(err, tc.err) {
				t.Fatalf("observation error = %v, want %v", err, tc.err)
			}
			if got := p.worker.IsConfirming(k); got != tc.confirming {
				t.Fatalf("buyer hint = %t, want %t", got, tc.confirming)
			}
			if got := p.calls.Load(); got != tc.calls {
				t.Fatalf("RPC calls = %d, want %d", got, tc.calls)
			}
		})
	}
}

func TestUSDCPreviewScopedReceiptAndExpiry(t *testing.T) {
	for _, mode := range []string{"confirmed", "wrong token", "wrong chain", "receipt mismatch", "reorg", "expired before inclusion", "duplicate coordinate", "provider error", "stale scope", "generation", "already finalized", "finality regression"} {
		t.Run(mode, func(t *testing.T) {
			p := newScopedPreconfirmFixture(t, USDC, 100, 102, 102, 0, false)
			stale := false
			generation := uint64(2)
			published := time.Now()
			lane := NewUSDCConfirmationLane(p.worker.source, func(addrs []string) Status {
				if stale || len(addrs) != 1 || addrs[0] != a {
					return Status{}
				}
				return Status{Finalized: 100, Cursor: 100, LastCheck: published, SourceGeneration: generation}
			})
			k := p.invoice()
			// Block time is in the immutable interval; the viewer returns just
			// after expiry. Changing read grace must never change eligibility.
			p.at = p.at.Add(-5 * time.Second)
			k.CreatedAt = p.at.Add(-time.Minute)
			k.ExpiresAt = p.at.Add(2 * time.Second)
			cs := []ConfirmationCandidate{k}
			switch mode {
			case "already finalized":
				p.providerFinalized = 102
			case "finality regression":
				p.providerFinalized = 99
			case "wrong token":
				p.returnedContract = USDT
			case "wrong chain":
				p.wrongChain.Store(true)
			case "receipt mismatch":
				p.missing.Store(true)
			case "reorg":
				p.reorg.Store(true)
			case "expired before inclusion":
				k.ExpiresAt = p.at
				cs[0] = k
			case "duplicate coordinate":
				other := k
				other.TradeID = "other"
				cs = append(cs, other)
			case "provider error":
				p.rate.Store(true)
			}
			err := lane.Observe(t.Context(), cs)
			if mode == "wrong token" && (err == nil || p.receipts.Load() != 0) {
				t.Fatalf("foreign USDT log was not rejected before receipts: %v", err)
			}
			if mode == "generation" {
				generation++
			}
			if mode == "stale scope" {
				stale = true
			}
			if got := lane.IsConfirming(k); got != (mode == "confirmed") {
				t.Fatalf("confirming=%v err=%v", got, err)
			}
			if mode == "confirmed" && (p.receipts.Load() != 1 || p.calls.Load() != 6) {
				t.Fatal("inclusion not verified/bounded")
			}
		})
	}
}

func TestUSDCPreviewPriorityClearsCachedPositive(t *testing.T) {
	p := newScopedPreconfirmFixture(t, USDC, 100, 102, 102, 0, false)
	source := p.worker.source
	source.EnableUSDCPreviewPriority()
	lane := NewUSDCConfirmationLane(source, func([]string) Status { return p.worker.Status() })
	k := p.invoice()
	cs := []ConfirmationCandidate{k}
	if err := lane.Observe(t.Context(), cs); err != nil || !lane.IsConfirming(k) {
		t.Fatal("initial real provisional proof", err)
	}
	before := p.calls.Load()
	due := func() { lane.cache.mu.Lock(); lane.cache.next = time.Time{}; lane.cache.mu.Unlock() }
	due()
	end := source.USDCFinancialScope()
	err := lane.Observe(t.Context(), cs)
	end()
	if err != nil || lane.IsConfirming(k) || p.calls.Load() != before || !lane.cache.cooldown.IsZero() || time.Until(lane.cache.next) <= 0 {
		t.Fatal("local deferral sent traffic, retained a hint or changed source cooldown", err)
	}
	// A true provider 429 retains its own Retry-After, unlike local deferral.
	due()
	p.rate.Store(true)
	if e := lane.Observe(t.Context(), cs); !errors.Is(e, ErrUnavailable) || time.Until(lane.cache.cooldown) < 89*time.Second || p.calls.Load() != before+1 {
		t.Fatal("provider cooldown lost", e)
	}
}

func TestUSDCPreviewYieldsMidProof(t *testing.T) {
	p := newScopedPreconfirmFixture(t, USDC, 100, 102, 102, 0, false)
	p.entered, p.resume = make(chan struct{}), make(chan struct{})
	h := p.worker.source
	h.EnableUSDCPreviewPriority()
	lane := NewUSDCConfirmationLane(h, func([]string) Status { return p.worker.Status() })
	k := p.invoice()
	done := make(chan error, 1)
	go func() { done <- lane.Observe(t.Context(), []ConfirmationCandidate{k}) }()
	select {
	case <-p.entered:
	case <-time.After(3 * time.Second):
		close(p.resume)
		t.Fatal("did not enter eligible optional logs")
	}
	end := h.USDCFinancialScope()
	defer end()
	// The already-admitted second request returns a matching log. The
	// subsequent chain/receipt/ancestry RPCs are not admitted.
	close(p.resume)
	if err := <-done; err != nil || lane.IsConfirming(k) || p.receipts.Load() != 0 || p.calls.Load() != 2 || !lane.cache.cooldown.IsZero() {
		t.Fatal("partial provisional evidence escaped or spent another start", err, p.calls.Load(), p.receipts.Load())
	}
}

func TestFinancial429DefersInFlightPreviewOnTheSameClient(t *testing.T) {
	t.Run("HTTP 429", func(t *testing.T) { requireFinancialQuotaPreviewYield(t, false) })
	t.Run("HTTP 200 RPC quota", func(t *testing.T) { requireFinancialQuotaPreviewYield(t, true) })
}

func requireFinancialQuotaPreviewYield(t *testing.T, rpcRate bool) {
	t.Helper()
	p := newPreconfirmFixture(t)
	p.entered, p.resume = make(chan struct{}), make(chan struct{})
	h, w, k := p.worker.source, p.worker, p.invoice()
	done := make(chan error, 1)
	go func() { done <- w.ObserveConfirming(t.Context(), []ConfirmationCandidate{k}) }()
	select {
	case <-p.entered:
	case <-time.After(3 * time.Second):
		close(p.resume)
		t.Fatal("preview did not enter its eligible logs call")
	}

	quota := &p.rate
	if rpcRate {
		quota = &p.rpcRate
	}
	quota.Store(true)
	began := time.Now()
	_, financialErr := h.Finalized(t.Context())
	quota.Store(false)
	close(p.resume)
	if err := <-done; err != nil || !errors.Is(financialErr, ErrUnavailable) ||
		w.IsConfirming(k) || p.receipts.Load() != 0 || p.calls.Load() != 3 || !w.confirmations.cooldown.IsZero() {
		t.Fatal("429 let optional proof proceed or changed normal handling", err, financialErr, p.calls.Load())
	}
	until := h.previewQuotaUntil.Load()
	if until == nil || until.Before(began.Add(90*time.Second)) || !h.previewQuotaPaused(began.Add(89*time.Second)) ||
		h.previewQuotaPaused(*until) || new(HTTP).previewQuotaPaused(began) {
		t.Fatal("preview gate lost its exact client scope or deadline")
	}
	if _, err := h.Finalized(t.Context()); err != nil || p.calls.Load() != 5 {
		t.Fatal("the optional gate changed the financial caller", err)
	}
}

func TestExpiredFinancial429DoesNotResurrectPriorConfirmation(t *testing.T) {
	p := newPreconfirmFixture(t)
	w, k := p.worker, p.invoice()
	if err := w.ObserveConfirming(t.Context(), []ConfirmationCandidate{k}); err != nil || !w.IsConfirming(k) {
		t.Fatal("initial proof missing", err)
	}
	// Put an already expired short quota window just after the cached proof.
	// No sleeping and no weakening the ordinary confirmation freshness checks.
	checked := w.confirmations.checked
	w.source.noteFinancialPreviewQuota("1", checked.Add(time.Nanosecond-time.Second))
	if w.IsConfirming(k) {
		t.Fatal("expired quota made pre-quota evidence visible without verification")
	}
	p.due()
	if err := w.ObserveConfirming(t.Context(), []ConfirmationCandidate{k}); err != nil ||
		!w.IsConfirming(k) || p.calls.Load() != 10 {
		t.Fatal("fresh complete proof did not restore the hint", err, p.calls.Load())
	}
}
