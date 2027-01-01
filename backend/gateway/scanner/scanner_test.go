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
	"testing"
)

var a = "0x" + strings.Repeat("a", 40)
var b = "0x" + strings.Repeat("b", 40)
var txh = "0x" + strings.Repeat("8", 64)

func hd(n uint64) Header {
	return Header{Height: n, Time: 1700000000 + n, Hash: fmt.Sprintf("0x%064x", n+1)}
}
func logAt(n, ix uint64, to string) Log {
	return Log{Address: USDT, Topics: []string{Transfer, "0x" + strings.Repeat("0", 24) + b[2:], "0x" + strings.Repeat("0", 24) + to[2:]}, Data: fmt.Sprintf("0x%064x", uint64(123)), Tx: txh, BlockHash: hd(n).Hash, Number: hexQ(n), TxIndex: "0x2", Index: hexQ(ix)}
}

type mem struct {
	cur     []Cursor
	evs     []Event
	commits int
	halted  bool
}

func (m *mem) Snapshot(context.Context) ([]Cursor, error) {
	return append([]Cursor(nil), m.cur...), nil
}
func (m *mem) CommitRange(_ context.Context, c []Cursor, h Header, e []Event) error {
	m.commits++
	m.evs = append(m.evs, e...)
	for i := range c {
		m.cur[i].Height = h.Height
		m.cur[i].Hash = h.Hash
	}
	return nil
}
func (m *mem) Halt(context.Context, []Cursor, Header) error { m.halted = true; return nil }

type fake struct {
	end     uint64
	table   []Log
	receipt Receipt
	err     error
	cap     uint64
	queries int
}

func (f *fake) Finalized(context.Context) (Header, error)          { return hd(f.end), nil }
func (f *fake) Header(_ context.Context, n uint64) (Header, error) { return hd(n), nil }
func (f *fake) Logs(_ context.Context, lo, hi uint64, add []string) ([]Log, error) {
	f.queries++
	if f.cap > 0 && hi-lo+1 > f.cap {
		return nil, ErrRange
	}
	return f.table, nil
}
func (f *fake) Receipt(context.Context, string) (Receipt, error) { return f.receipt, f.err }
func fixture() (*fake, *mem, *Scanner) {
	t0 := logAt(11, 8, a)
	t1 := logAt(11, 9, b)
	other := logAt(11, 7, b)
	other.Address = b
	f := &fake{end: 12, table: []Log{t1, t0}, receipt: Receipt{Tx: txh, BlockHash: hd(11).Hash, Number: "0xb", TxIndex: "0x2", Status: "0x1", Logs: []Log{other, t0, t1}}}
	m := &mem{cur: []Cursor{{a, 10, hd(10).Hash}, {b, 10, hd(10).Hash}}}
	return f, m, &Scanner{Source: f, Store: m, MaxBlocks: 64, GroupSize: 32}
}
func TestFilteredReceiptOrdinals(t *testing.T) {
	f, m, s := fixture()
	f.table = append(f.table, f.table[0])
	ok, e := s.Step(context.Background())
	if !ok || e != nil || m.commits != 1 || m.cur[0].Height != 12 || len(m.evs) != 2 {
		t.Fatal(ok, e, m)
	}
	for i, v := range m.evs {
		if v.Ordinal != uint64(i+1) || v.GlobalIndex != uint64(i+8) || v.RawAmount != "123" || v.BlockTime != hd(11).Time || v.Contract != USDT {
			t.Fatal(v)
		}
	}
	if m.evs[0].Recipient != a || m.evs[1].Recipient != b {
		t.Fatal(m.evs)
	}
}

// groupedRangeSource checks the stock Step's one-recipient query order
// without a network source. Its independent receipt comes from fixture().
type groupedRangeSource struct {
	*fake
	calls []string
	logs  func(uint64, uint64, string) []Log
}

func (f *groupedRangeSource) Finalized(ctx context.Context) (Header, error) {
	f.calls = append(f.calls, "finalized")
	return f.fake.Finalized(ctx)
}

func (f *groupedRangeSource) Header(ctx context.Context, n uint64) (Header, error) {
	f.calls = append(f.calls, fmt.Sprintf("header:%d", n))
	return f.fake.Header(ctx, n)
}

func (f *groupedRangeSource) Logs(_ context.Context, lo, hi uint64, as []string) ([]Log, error) {
	if len(as) != 1 || as[0] != a && as[0] != b {
		return nil, ErrInvalid
	}
	group := "A"
	if as[0] == b {
		group = "B"
	}
	f.calls = append(f.calls, fmt.Sprintf("%s:%d-%d", group, lo, hi))
	return f.logs(lo, hi, as[0]), nil
}

func (f *groupedRangeSource) Receipt(ctx context.Context, tx string) (Receipt, error) {
	f.calls = append(f.calls, "receipt")
	if tx != txh {
		return Receipt{}, ErrInvalid
	}
	return f.fake.Receipt(ctx, tx)
}

func TestUSDTGroupObservationsStayScoped(t *testing.T) {
	for _, tc := range []struct {
		name          string
		overflow      bool
		wrongGroup    bool
		conflict      bool
		changeReceipt bool
		wantHeight    uint64
		wantErr       error
		wantCalls     []string
	}{
		{
			name: "ordinary", wantHeight: 12,
			wantCalls: []string{"finalized", "header:10", "A:11-12", "B:11-12", "header:12", "receipt", "header:11"},
		},
		{
			name: "overflow_discards_prefix", overflow: true, wantHeight: 11,
			wantCalls: []string{"finalized", "header:10", "A:11-12", "B:11-12", "A:11-11", "B:11-11", "header:11", "receipt"},
		},
		{
			name: "overflow_still_rejects_wrong_group", overflow: true, wrongGroup: true, wantErr: ErrInvalid,
			wantCalls: []string{"finalized", "header:10", "A:11-12", "B:11-12"},
		},
		{
			name: "same_key_conflict", conflict: true, wantErr: ErrInvalid,
			wantCalls: []string{"finalized", "header:10", "A:11-12", "B:11-12", "header:12"},
		},
		{
			name: "receipt_is_independent", changeReceipt: true, wantErr: ErrInvalid,
			wantCalls: []string{"finalized", "header:10", "A:11-12", "B:11-12", "header:12", "receipt", "header:11"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, store, scan := fixture()
			logA, logB := base.table[1], base.table[0]
			otherAmount := fmt.Sprintf("0x%064x", 999)
			wideA := []Log{logA, logA} // exact replay inside one group
			if tc.overflow {
				future := logAt(12, 8, a)
				future.Tx = "0x" + strings.Repeat("9", 64)
				wideA = make([]Log, 8192)
				wideA[0] = logA
				for i := 1; i < len(wideA); i++ {
					wideA[i] = future
				}
			}
			if tc.conflict {
				wideA[1].Data = otherAmount
			}
			if tc.changeReceipt {
				base.receipt.Logs[1].Data = otherAmount
			}
			source := &groupedRangeSource{fake: base, logs: func(_, hi uint64, group string) []Log {
				if group == a {
					if hi == 12 {
						return wideA
					}
					return []Log{logA}
				}
				if tc.wrongGroup {
					// A is watched by Step, but not by B's requested group.
					return []Log{logA}
				}
				return []Log{logB}
			}}
			scan.Source, scan.GroupSize = source, 1
			ok, err := scan.Step(context.Background())
			if ok != (tc.wantErr == nil) || !errors.Is(err, tc.wantErr) || !slices.Equal(source.calls, tc.wantCalls) {
				t.Fatalf("unexpected result or request sequence: ok=%t err=%v calls=%v", ok, err, source.calls)
			}
			if tc.wantErr != nil {
				if store.commits != 0 || len(store.evs) != 0 || store.cur[0].Height != 10 || store.cur[1].Height != 10 {
					t.Fatal("rejected prefix advanced")
				}
				return
			}
			if store.commits != 1 || len(store.evs) != 2 || store.cur[0].Height != tc.wantHeight || store.cur[1].Height != tc.wantHeight {
				t.Fatal("expected one committed range and its two unique events")
			}
			for i, ev := range store.evs {
				if ev.Recipient != store.cur[i].Recipient || ev.RawAmount != "123" || ev.GlobalIndex != uint64(i+8) ||
					ev.Ordinal != uint64(i+1) || ev.BlockHeight != 11 || ev.BlockTime != hd(11).Time {
					t.Fatal("changed group, receipt ordinal, exact amount or event order")
				}
			}
		})
	}
}

func TestNoPartialAdvance(t *testing.T) {
	for _, c := range []struct {
		name   string
		mutate func(*fake)
	}{
		{"missing receipt", func(f *fake) { f.err = ErrUnavailable }},
		{"wrong receipt status", func(f *fake) { f.receipt.Status = "0x0" }},
		{"unfinalized block", func(f *fake) { f.end = 10; f.table[0].Number = "0xb" }},
		{"truncated receipt", func(f *fake) { f.receipt.Logs = f.receipt.Logs[:2] }},
		{"omitted filtered log apparent in full receipt", func(f *fake) { f.table = f.table[:1] }},
		{"wrong contract", func(f *fake) { f.table[0].Address = b }},
		{"wrong amount", func(f *fake) { f.table[0].Data = fmt.Sprintf("0x%064x", 999) }},
		{"receipt block mismatch", func(f *fake) { f.receipt.BlockHash = hd(103).Hash }},
		{"malformed response", func(f *fake) { f.table = nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, m, s := fixture()
			c.mutate(f)
			ok, e := s.Step(context.Background())
			if ok || m.commits != 0 || m.cur[0].Height != 10 || e == nil && c.name != "unfinalized block" {
				t.Fatal(ok, e, m)
			}
		})
	}
}
func TestRangeCapAndEmptyRecovery(t *testing.T) {
	f, m, s := fixture()
	f.table = []Log{}
	f.end = 48
	f.cap = 6
	prev := m.cur[0].Height
	for prev < f.end {
		ok, e := s.Step(context.Background())
		if !ok || e != nil || m.cur[0].Height <= prev || m.cur[0].Height-prev > f.cap {
			t.Fatal(ok, e, m)
		}
		prev = m.cur[0].Height
	}
	if f.queries < 8 || m.commits < 7 || len(m.evs) != 0 {
		t.Fatal(f.queries, m)
	}
}
func TestConflictingFinalizedCursor(t *testing.T) {
	_, m, s := fixture()
	m.cur[0].Hash = hd(9).Hash
	m.cur[1].Hash = m.cur[0].Hash
	ok, e := s.Step(context.Background())
	if ok || !m.halted || !errors.Is(e, ErrFinality) || m.commits != 0 {
		t.Fatal(ok, e, m)
	}
}
func TestRPCWire(t *testing.T) {
	var methods []string
	var fail string
	var count int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Method string
			Params []json.RawMessage
		}
		if e := json.NewDecoder(r.Body).Decode(&q); e != nil {
			t.Error(e)
			return
		}
		methods = append(methods, q.Method)
		count++
		if fail == "range" {
			w.WriteHeader(413)
			return
		}
		if fail == "429" {
			w.WriteHeader(429)
			return
		}
		if fail == "partial" {
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":[],"truncated":true}`)
			return
		}
		var result any
		switch q.Method {
		case "eth_chainId":
			result = "0x38"
		case "eth_getBlockByNumber":
			if string(q.Params[0]) != `"finalized"` || string(q.Params[1]) != "false" {
				t.Error("unexpected header request")
			}
			result = map[string]any{"number": "0xb", "hash": hd(11).Hash, "timestamp": "0x1100"}
		case "eth_getLogs":
			var filter map[string]any
			json.Unmarshal(q.Params[0], &filter)
			ts := filter["topics"].([]any)
			if filter["address"] != USDT || filter["fromBlock"] != "0x1" || filter["toBlock"] != "0x4" || ts[0] != Transfer || ts[1] != nil || ts[2].([]any)[0] != "0x"+strings.Repeat("0", 24)+a[2:] {
				t.Error(filter)
			}
			result = []any{}
		default:
			t.Error(q.Method)
		}
		json.NewEncoder(w).Encode(map[string]any{"id": 1, "jsonrpc": "2.0", "result": result})
	}))
	defer srv.Close()
	h, e := NewHTTP(srv.URL, 512)
	if e != nil {
		t.Fatal(e)
	}
	defer h.Close()
	c := context.Background()
	head, e := h.Finalized(c)
	if e != nil || head.Height != 11 {
		t.Fatal(head, e)
	}
	if x, e := h.Logs(c, 1, 4, []string{a}); e != nil || len(x) != 0 {
		t.Fatal(x, e)
	}
	if strings.Join(methods, ",") != "eth_chainId,eth_getBlockByNumber,eth_getLogs" {
		t.Fatal(methods)
	}
	for _, x := range []struct {
		name  string
		want  error
		calls int
	}{{"range", ErrRange, 1}, {"partial", ErrInvalid, 1}, {"429", ErrUnavailable, 1}} {
		before := count
		fail = x.name
		_, e := h.Logs(c, 1, 4, []string{a})
		if !errors.Is(e, x.want) || count-before != x.calls {
			t.Fatal(x, e, count-before)
		}
	}
}

type moving struct {
	fake
	finished uint64
}

func (m *moving) Finalized(context.Context) (Header, error) { m.end++; return hd(m.end), nil }
func TestThirtyHourBacklogOnGrowingChain(t *testing.T) {
	// A BSC-like deterministic 0.45s/height, 240k height backlog = 30h.
	// An RPC with a range cap and a moving head cannot be recovered by
	// a fixed lookback or jumping ahead. Measure continuity of every prefix.
	src := &moving{fake: fake{end: 240100, table: []Log{}, cap: 64}}
	st := &mem{cur: []Cursor{{a, 100, hd(100).Hash}}}
	s := Scanner{Source: src, Store: st, MaxBlocks: 512, GroupSize: 8}
	for i := 0; i < 10000; i++ {
		before := st.cur[0].Height
		ok, e := s.Step(context.Background())
		if e != nil || !ok || st.cur[0].Height-before > 64 {
			t.Fatal(ok, e, before, st.cur)
		}
		if st.cur[0].Height == src.end {
			if st.commits < 3750 {
				t.Fatal("skipped historical range")
			}
			return
		}
	}
	t.Fatal("did not catch up on a growing chain")
}
