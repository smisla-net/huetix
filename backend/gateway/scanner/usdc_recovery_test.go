package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type usdcResumeFixture struct {
	cursors []Cursor
	events  []Event
}

func (d *usdcResumeFixture) Snapshot(context.Context) ([]Cursor, error) {
	return slices.Clone(d.cursors), nil
}
func (*usdcResumeFixture) SupportsTokenScope(s TokenScope) bool { return s == USDCOnly }
func (d *usdcResumeFixture) CommitTokenAdmissionRange(ctx context.Context, c []Cursor, h Header, e []Event) error {
	return d.CommitRange(ctx, c, h, e)
}
func (d *usdcResumeFixture) CommitRange(_ context.Context, c []Cursor, h Header, e []Event) error {
	if !slices.Equal(c, d.cursors) || h.Height <= c[0].Height {
		return ErrStale
	}
	for i := range d.cursors {
		d.cursors[i].Height, d.cursors[i].Hash = h.Height, h.Hash
	}
	d.events = append(d.events, e...)
	return nil
}

func TestUSDCRecoverySavedCohort(t *testing.T) {
	ctx, done := context.WithTimeout(t.Context(), 8*time.Second)
	defer done()
	now := time.Now().Unix()
	hash := func(h int) string { return fmt.Sprintf("0x%064x", h) }
	a, b := "0x"+strings.Repeat("a", 40), "0x"+strings.Repeat("b", 40)
	d := &usdcResumeFixture{cursors: []Cursor{{a, 100, hash(100)}, {b, 100, hash(100)}}}
	payment := Log{Address: USDC, Topics: []string{Transfer, hash(1), "0x" + strings.Repeat("0", 24) + a[2:]},
		Data: hash(500), Tx: hash(888), BlockHash: hash(102), Number: "0x66", TxIndex: "0x0", Index: "0x0"}
	var primaryLogs, reserveLogs, receipts atomic.Int32
	var badSecond, restored atomic.Bool
	client := func(primary bool) *HTTP {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Method string
				Params []json.RawMessage
			}
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&req) != nil {
				w.WriteHeader(400)
				return
			}
			var result any
			switch req.Method {
			case "eth_chainId":
				result = "0x38"
			case "eth_getBlockByNumber":
				n := 102
				switch string(req.Params[0]) {
				case `"0x64"`:
					n = 100
				case `"0x65"`:
					n = 101
				case `"0x66"`, `"finalized"`:
				default:
					w.WriteHeader(400)
					return
				}
				id := hash(n)
				if n == 101 && !primary && badSecond.Load() {
					id = hash(666)
				}
				result = map[string]string{"number": fmt.Sprintf("0x%x", n), "hash": id, "timestamp": fmt.Sprintf("0x%x", now+int64(n)-102)}
			case "eth_getLogs":
				if primary {
					primaryLogs.Add(1)
					if !restored.Load() {
						w.WriteHeader(403)
						return
					}
				} else {
					reserveLogs.Add(1)
				}
				var filter struct{ FromBlock, ToBlock, Address string }
				if json.Unmarshal(req.Params[0], &filter) != nil || filter.FromBlock != "0x65" || filter.ToBlock != "0x66" || filter.Address != USDC {
					t.Error("wrong contract or resumed range")
					w.WriteHeader(400)
					return
				}
				result = []Log{payment}
			case "eth_getTransactionReceipt":
				if primary || string(req.Params[0]) != `"`+payment.Tx+`"` {
					t.Error("unpinned receipt")
					w.WriteHeader(400)
					return
				}
				receipts.Add(1)
				result = Receipt{Tx: payment.Tx, BlockHash: payment.BlockHash, Number: payment.Number, TxIndex: payment.TxIndex, Status: "0x1", Logs: []Log{payment}}
			default:
				w.WriteHeader(400)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
		}))
		t.Cleanup(srv.Close)
		h, err := NewHTTP(srv.URL, 8192)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(h.Close)
		return h
	}
	primary, reserve := client(true), client(false)
	pair := func(age time.Duration) *USDCRecovery {
		p, e := NewUSDCRecovery(primary, reserve, age, age, 128)
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	pick := func(context.Context, uint64) (Store, error) { return d, nil }
	saved := func(ctx context.Context, _ uint64) ([]Cursor, error) { return d.Snapshot(ctx) }
	anchors := func(context.Context, uint64) ([]Cursor, error) {
		// Include a distinct saved anchor outside the oldest cohort.
		return []Cursor{{Height: 100, Hash: hash(100)}, {Height: 101, Hash: hash(101)}}, nil
	}
	p := pair(time.Second)
	for range 2 {
		if _, moved, e := p.Step(ctx, anchors, pick); moved || !errors.Is(e, ErrSourceHistory) {
			t.Fatal("unproven depth accepted", moved, e)
		}
	}
	if primaryLogs.Load()+reserveLogs.Load() != 0 || len(d.events) > 0 {
		t.Fatal("queried history outside configured coverage")
	}
	badSecond.Store(true)
	p = pair(time.Hour)
	if _, moved, e := p.Step(ctx, anchors, pick); moved || !errors.Is(e, ErrUnavailable) {
		t.Fatal("expected primary logs 403", moved, e)
	}
	if _, moved, e := p.Step(ctx, anchors, pick); moved || !errors.Is(e, ErrSourceHold) || reserveLogs.Load() != 0 || d.cursors[0].Height != 100 {
		t.Fatal("reserve ignored sibling checkpoint", moved, e)
	}
	badSecond.Store(false)
	p = pair(time.Hour)
	if _, moved, e := p.Step(ctx, anchors, pick); moved || !errors.Is(e, ErrUnavailable) || d.cursors[1].Height != 100 || len(d.events) != 0 {
		t.Fatal("failed archive read moved the cohort", moved, e)
	}
	if src, _ := p.ColdSource(); src != nil {
		t.Fatal("failed source still authorized")
	}
	if _, moved, e := p.Step(ctx, anchors, pick); !moved || e != nil {
		t.Fatal("archive reserve failed", moved, e)
	}
	if src, _ := p.ColdSource(); src != reserve || len(d.events) != 1 || d.events[0].Recipient != a || d.events[0].RawAmount != "500" ||
		d.cursors[0].Height != 102 || d.cursors[1].Height != 102 || primaryLogs.Load() != 2 || reserveLogs.Load() != 1 || receipts.Load() != 1 {
		t.Fatal("expected one verified A event, no B event, both exact cursors")
	}
	restored.Store(true)
	if _, moved, e := p.Step(ctx, saved, pick); e != nil || moved || p.Status().ActiveSource != SourceReserve {
		t.Fatal("healthy reserve was displaced", e)
	}
	p = pair(time.Hour)
	if _, moved, e := p.Step(ctx, saved, pick); e != nil || moved || p.Status().ActiveSource != SourcePrimary || len(d.events) != 1 || receipts.Load() != 1 {
		t.Fatal("restart skipped handback check or replayed payment", e)
	}
	// A cold receipt can be unavailable even when the tip still verifies.
	// This must trigger fresh anchor qualification, not a blind RPC retry.
	_, epoch := p.ColdSource()
	if unlock, ok := p.TryPinCold(primary, epoch); !ok {
		t.Fatal("qualified generation not pinnable")
	} else {
		if p.mu.TryLock() {
			p.mu.Unlock()
			t.Fatal("scanner could rotate during cold commit")
		}
		if p.coldMu.TryLock() {
			p.coldMu.Unlock()
			t.Fatal("hold could invalidate a committed lease")
		}
		unlock()
	}
	p.RejectCold(epoch, &rpcCooldownError{after: time.Hour, explicit: true})
	if src, _ := p.ColdSource(); src != nil {
		t.Fatal("failed cold lane still usable")
	}
	if _, moved, e := p.Step(ctx, saved, pick); e != nil || moved || p.Status().ActiveSource != SourceReserve || len(d.events) != 1 {
		t.Fatal("cold rejection did not requalify the reserve", e)
	}
	if unlock, ok := p.TryPinCold(primary, epoch); ok {
		unlock()
		t.Fatal("stale generation obtained a cold permit")
	}
	if p.selector.lanes[0].retryAt.Before(time.Now().Add(59 * time.Minute)) {
		t.Fatal("primary retry window dropped")
	}
	p.RejectCold(epoch, ErrUnavailable)
	if src, _ := p.ColdSource(); src != reserve {
		t.Fatal("late failure invalidated a new generation")
	}
}
