package scanner

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type readyCursorProbe struct {
	address, hash string
	started       chan struct{}
	complete      <-chan struct{}
	allowRecovery bool
	readErr       [2]error
	secondRead    func()
	reads         atomic.Int32
}

func (p *readyCursorProbe) Connect(context.Context) (driver.Conn, error) {
	return readyCursorConn{probe: p}, nil
}
func (*readyCursorProbe) Driver() driver.Driver { return nil }

type readyCursorConn struct{ probe *readyCursorProbe }

func (readyCursorConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected prepare")
}
func (c readyCursorConn) Begin() (driver.Tx, error) {
	if !c.probe.allowRecovery {
		return nil, errors.New("unexpected transaction")
	}
	return readyReadTx{}, nil
}
func (readyCursorConn) Close() error { return nil }

type readyReadTx struct{}

func (readyReadTx) Commit() error   { return nil }
func (readyReadTx) Rollback() error { return nil }

func (c readyCursorConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	p := c.probe
	if strings.HasPrefix(q, "SELECT c.height FROM huetix_m0.scan_cursors") && len(args) == 1 && args[0].Value == p.address {
		read := p.reads.Add(1)
		switch read {
		case 1:
			p.started <- struct{}{}
			select {
			case <-p.complete:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		case 2:
			if !p.allowRecovery {
				return nil, errors.New("duplicate readiness read")
			}
			if p.secondRead != nil {
				p.secondRead()
			}
		default:
			return nil, errors.New("duplicate readiness read")
		}
		if err := p.readErr[read-1]; err != nil {
			return nil, err
		}
		return &readyCursorRow{cols: []string{"height"}, row: []driver.Value{int64(100)}}, nil
	}
	if p.allowRecovery && len(args) == 0 {
		// The recovery Step stays at the saved head. No candidate addresses,
		// range logs, PG writes or receipt/settlement paths are expected.
		switch {
		case strings.HasPrefix(q, "SELECT r.address FROM huetix_m0.recipients"):
			return &readyCursorRow{cols: []string{"address"}}, nil
		case strings.HasPrefix(q, "WITH first AS"):
			return &readyCursorRow{cols: []string{"recipient", "height", "block_hash"}, row: []driver.Value{p.address, int64(100), p.hash}}, nil
		case strings.HasPrefix(q, "SELECT recipient,why,lo,hi"):
			return &readyCursorRow{cols: []string{"recipient", "why", "lo", "hi"}}, nil
		case strings.HasPrefix(q, "SELECT min(height) FROM huetix_m0.scan_cursors"):
			return &readyCursorRow{cols: []string{"min"}, row: []driver.Value{int64(100)}}, nil
		}
	}
	return nil, errors.New("unexpected readiness query")
}

type readyCursorRow struct {
	cols []string
	row  []driver.Value
}

func (r *readyCursorRow) Columns() []string { return r.cols }
func (*readyCursorRow) Close() error        { return nil }
func (r *readyCursorRow) Next(dst []driver.Value) error {
	if r.row == nil {
		return io.EOF
	}
	copy(dst, r.row)
	r.row = nil
	return nil
}

type readySourceTransport func(*http.Request) (*http.Response, error)

func (f readySourceTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The same eligible cursor is returned after a real stock Step publishes a
// refusal. This is not the existing race where the DB cursor itself changes.
func TestBSCReadyBracketsCursorWithCurrentSource(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		swap, fault, lower, recover, want bool
	}{
		{name: "healthy_primary", want: true},
		{name: "primary_refused_during_cursor_read", fault: true},
		{name: "lower_finalized_cannot_hide_original_backlog", lower: true},
		{name: "same_primary_refuses_then_recovers_during_read", fault: true, recover: true},
		{name: "reserve_to_primary_to_reserve_new_generation", swap: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			address := "0x" + strings.Repeat("a1", 20)
			complete := make(chan struct{})
			hash := "0x" + strings.Repeat("ab", 32)
			probe := &readyCursorProbe{address: address, hash: hash, started: make(chan struct{}, 1), complete: complete, allowRecovery: tc.recover}
			db := sql.OpenDB(probe)
			defer db.Close()
			const primary, backup = "https://primary.example.invalid", "https://backup.example.invalid"
			var reserve string
			if tc.swap {
				reserve = backup
			}
			w, err := NewWorkerWithReserve(db, primary, reserve, Config{})
			if err != nil {
				t.Fatal(err)
			}
			defer w.source.Close()
			var calls int
			refusing := tc.fault
			at := time.Now().Unix()
			w.source.client.Transport = readySourceTransport(func(req *http.Request) (*http.Response, error) {
				var request struct {
					Method string            `json:"method"`
					Params []json.RawMessage `json:"params"`
				}
				if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
					return nil, err
				}
				calls++
				switch request.Method {
				case "eth_chainId":
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
						Body: io.NopCloser(strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":\"0x38\"}"))}, nil
				case "eth_getBlockByNumber":
					if len(request.Params) != 2 || string(request.Params[0]) != "\"finalized\"" || string(request.Params[1]) != "false" {
						return nil, errors.New("wrong source view requested")
					}
					if refusing {
						return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"7"}},
							Body: io.NopCloser(strings.NewReader(""))}, nil
					}
					result := fmt.Sprintf("{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"number\":\"0x64\",\"hash\":%q,\"timestamp\":\"0x%x\"}}", hash, at)
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
						Body: io.NopCloser(strings.NewReader(result))}, nil
				default:
					return nil, fmt.Errorf("unexpected stock method %q", request.Method)
				}
			})
			finalized := uint64(102)
			if tc.lower {
				finalized = 200
			}
			if tc.recover {
				finalized = 100
			}
			w.status = Status{Cursor: 100, Finalized: finalized, LastCheck: time.Now(), LastPassOK: true}
			if tc.swap {
				defer w.reserve.Close()
				w.selector.report(1, "ready", time.Time{})
				w.status.CheckedGeneration = w.selector.Status().Generation
			}
			type verdict struct {
				ok  bool
				err error
			}
			result := make(chan verdict, 1)
			go func() {
				ok, err := w.Ready(ctx, address)
				result <- verdict{ok, err}
			}()
			select {
			case <-probe.started:
			case <-ctx.Done():
				t.Fatal("did not reach the stock cursor read")
			}
			if tc.fault {
				if advanced, err := w.Step(ctx); advanced || !errors.Is(err, ErrUnavailable) {
					t.Fatalf("stock finalized refusal not observed: advanced=%t err=%v", advanced, err)
				}
				st := w.Status()
				if calls != 2 || st.Error == "" || st.LastPassOK || st.RecoveryState != "cooldown" ||
					st.Cursor != 100 || st.Finalized != finalized {
					t.Fatalf("expected denial without new cursor or finality: rpc=%d status=%+v", calls, st)
				}
			}
			if tc.lower {
				// The initial height 200 rejects cursor 100; the
				// later lower height would incorrectly make lag 50.
				w.mu.Lock()
				w.status.Finalized = 150
				w.status.LastCheck = time.Now()
				w.mu.Unlock()
			}
			if tc.recover {
				wait := time.NewTimer(time.Until(w.Status().RetryAt) + time.Millisecond)
				defer wait.Stop()
				select {
				case <-wait.C:
				case <-ctx.Done():
					t.Fatal("stock Retry-After did not expire inside the pending cursor read")
				}
				refusing = false
				if advanced, err := w.Step(ctx); advanced || err != nil {
					t.Fatalf("stock same-primary recovery failed: advanced=%t err=%v", advanced, err)
				}
				st := w.Status()
				if calls != 4 || !st.LastPassOK || !w.RecipientReadSourceReady(st) ||
					st.ActiveSource != SourcePrimary || st.SourceGeneration != 0 || st.Finalized != finalized {
					t.Fatalf("fixture did not actually recover the same primary: calls=%d status=%+v", calls, st)
				}
			}
			if tc.swap {
				// The identical endpoint name after a handback is not the
				// same qualification generation. It may be healthy for
				// another query, but cannot certify this in-flight SQL read.
				before := w.selector.Status().Generation
				w.selector.report(0, "ready", time.Time{})
				w.selector.report(1, "ready", time.Time{})
				w.mu.Lock()
				w.status.CheckedGeneration = w.selector.Status().Generation
				w.status.LastCheck = time.Now()
				w.mu.Unlock()
				now := w.Status()
				if now.ActiveSource != SourceReserve || now.SourceGeneration == before || !w.RecipientReadSourceReady(now) {
					t.Fatal("fixture did not install a fresh reserve generation")
				}
			}
			close(complete)
			select {
			case got := <-result:
				if got.err != nil || got.ok != tc.want {
					t.Fatalf("Ready=%t err=%v, want Ready=%t", got.ok, got.err, tc.want)
				}
			case <-ctx.Done():
				t.Fatal("cursor read did not return")
			}
			if probe.reads.Load() != 1 {
				t.Fatal("expected a single read of the durable cursor")
			}
			if tc.recover {
				if ok, err := w.Ready(ctx, address); !ok || err != nil || probe.reads.Load() != 2 || calls != 4 {
					t.Fatalf("a new read after recovery should pass without new RPC: Ready=%t err=%v", ok, err)
				}
			} else if !tc.fault && calls != 0 {
				t.Fatal("readiness unexpectedly called the provider")
			}
		})
	}
}

// Let the original observation expire while the durable read is blocked.
// A fresh successful pass on the same primary does not change the lane
// or epoch and must not renew that read. No sleeps, RPC or PG writes.
func TestBSCReadyDoesNotRenewExpiredCursorReadOnSamePrimary(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	address := "0x" + strings.Repeat("a1", 20)
	complete := make(chan struct{})
	probe := &readyCursorProbe{address: address, started: make(chan struct{}, 1), complete: complete, allowRecovery: true}
	db := sql.OpenDB(probe)
	defer db.Close()
	w, err := NewWorker(db, "https://primary.example.invalid", Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer w.source.Close()
	var rpc atomic.Int32
	w.source.client.Transport = readySourceTransport(func(*http.Request) (*http.Response, error) {
		rpc.Add(1)
		return nil, errors.New("unexpected provider request")
	})
	checked := time.Unix(1_700_000_000, 0).UTC()
	var clock atomic.Int64
	clock.Store(checked.UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	w.status = Status{Cursor: 100, Finalized: 102, LastCheck: checked, LastPassOK: true}
	ttl := 2*w.cfg.Poll + 20*time.Second
	if !w.recipientReadSourceReadyAt(w.Status(), checked.Add(ttl)) ||
		w.recipientReadSourceReadyAt(w.Status(), checked.Add(-time.Nanosecond)) {
		t.Fatal("the exact TTL is admissible, but a future observation is not")
	}
	type verdict struct {
		ok  bool
		err error
	}
	result := make(chan verdict, 1)
	go func() {
		ok, err := w.readyWithClock(ctx, address, now)
		result <- verdict{ok, err}
	}()
	select {
	case <-probe.started:
	case <-ctx.Done():
		t.Fatal("expected the original project cursor read")
	}
	fresh := checked.Add(ttl + time.Nanosecond)
	w.mu.Lock()
	w.status.LastCheck = fresh // same head, lane, epoch, and successful pass
	w.mu.Unlock()
	clock.Store(fresh.UnixNano())
	close(complete)
	select {
	case got := <-result:
		if got.ok || got.err != nil || probe.reads.Load() != 1 {
			t.Fatalf("expired original read: Ready=%t err=%v reads=%d", got.ok, got.err, probe.reads.Load())
		}
	case <-ctx.Done():
		t.Fatal("original cursor read did not finish")
	}
	if ok, err := w.readyWithClock(ctx, address, now); !ok || err != nil || probe.reads.Load() != 2 || rpc.Load() != 0 {
		t.Fatalf("fresh read: Ready=%t err=%v reads=%d rpc=%d", ok, err, probe.reads.Load(), rpc.Load())
	}
}
