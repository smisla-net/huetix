package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type laneFake struct {
	name              string
	now               time.Time
	head, cap         uint64
	finalErr, logsErr error
	badHeight         uint64
	changeFinalized   bool
	methods           []string
	ranges            [][2]uint64
}

func (s *laneFake) h(n uint64) Header {
	return Header{Height: n, Hash: hd(n).Hash, Time: uint64(s.now.Unix())}
}
func (s *laneFake) Finalized(context.Context) (Header, error) {
	s.methods = append(s.methods, "finalized")
	h := s.h(s.head)
	if s.changeFinalized {
		h.Hash = hd(s.head + 1).Hash
	}
	return h, s.finalErr
}
func (s *laneFake) Header(_ context.Context, n uint64) (Header, error) {
	s.methods = append(s.methods, fmt.Sprintf("header:%d", n))
	h := s.h(n)
	if n == s.badHeight {
		h.Hash = hd(n + 1).Hash
	}
	return h, nil
}
func (s *laneFake) Logs(_ context.Context, lo, hi uint64, _ []string) ([]Log, error) {
	s.methods = append(s.methods, "logs")
	s.ranges = append(s.ranges, [2]uint64{lo, hi})
	if s.logsErr != nil {
		return nil, s.logsErr
	}
	if s.cap != 0 && hi-lo+1 > s.cap {
		return nil, ErrRange
	}
	return []Log{}, nil
}
func (s *laneFake) Receipt(context.Context, string) (Receipt, error) {
	s.methods = append(s.methods, "receipt")
	return Receipt{}, errors.New("unexpected receipt")
}
func failoverLanes(t *testing.T) (*Failover, *laneFake, *laneFake, *time.Time) {
	t.Helper()
	now := time.Unix(1800000000, 0)
	a := &laneFake{name: SourcePrimary, now: now, head: 100, cap: 5}
	b := &laneFake{name: SourceReserve, now: now, head: 110}
	f, err := NewFailover(a, b)
	if err != nil {
		t.Fatal(err)
	}
	f.now = func() time.Time { a.now = now; b.now = now; return now }
	return f, a, b, &now
}

func TestPinnedPassCrossesNoRangeOrProvider(t *testing.T) {
	ctx := context.Background()
	f, p, r, clock := failoverLanes(t)
	disk := &mem{cur: []Cursor{{Recipient: a, Height: 10, Hash: hd(10).Hash}}}
	primary := &Scanner{Store: disk, MaxBlocks: 32, GroupSize: 8}
	reserve := &Scanner{Store: disk, MaxBlocks: 32, GroupSize: 8}
	loads := 0
	load := func(ctx context.Context) ([]Cursor, error) { loads++; return disk.Snapshot(ctx) }
	run := func(s *Scanner, want string) (bool, error) {
		t.Helper()
		pass, e := f.Begin(ctx, load)
		if e != nil {
			t.Fatal(e)
		}
		if pass.Lane != want {
			t.Fatal("selected", pass.Lane, want)
		}
		s.Source = confirmedSource{Source: pass.Source, head: pass.Head}
		ok, e := s.Step(ctx)
		f.Finish(pass, e)
		return ok, e
	}
	if ok, e := run(primary, SourcePrimary); !ok || e != nil || primary.learned.Load() != 4 || disk.cur[0].Height != 14 || loads != 1 {
		t.Fatal(ok, e, primary.learned.Load(), disk.cur, loads)
	}
	if len(r.methods) != 0 {
		t.Fatal("reserve queried while primary healthy", r.methods)
	}
	p.logsErr = &rpcCooldownError{after: 90 * time.Second, explicit: true}
	if ok, e := run(primary, SourcePrimary); ok || !errors.Is(e, ErrUnavailable) || disk.cur[0].Height != 14 || loads != 1 || len(r.methods) != 0 {
		t.Fatal("mixed pass advanced or contacted reserve", ok, e, disk.cur, loads, r.methods)
	}
	if ok, e := run(reserve, SourceReserve); !ok || e != nil || disk.cur[0].Height != 46 || loads != 2 || len(r.ranges) != 1 || r.ranges[0] != [2]uint64{15, 46} {
		t.Fatal("reserve was not pinned contiguous at full window", ok, e, disk.cur, loads, r.ranges)
	}
	if got := strings.Join(r.methods, ","); got != "finalized,header:14,header:14,logs,header:46" {
		t.Fatal("anchor before ordinary read/commit; reuse finalized", got)
	}
	before := len(p.methods)
	gen := f.Status().Generation
	*clock = clock.Add(10 * time.Minute)
	p.logsErr = nil
	if ok, e := run(reserve, SourceReserve); !ok || e != nil || len(p.methods) != before || f.Status().Generation != gen || loads != 2 {
		t.Fatal("nonsticky or requalifying active reserve", ok, e, loads, f.Status())
	}
}

func TestBehindEveryDurableAnchorNotJustOldest(t *testing.T) {
	for _, behind := range []uint64{36, 19} {
		t.Run(fmt.Sprint(behind), func(t *testing.T) {
			ctx := context.Background()
			f, p, r, clock := failoverLanes(t)
			p.finalErr = &rpcCooldownError{after: time.Hour, explicit: true}
			r.head = 155 - behind
			calls := 0
			load := func(context.Context) ([]Cursor, error) {
				calls++
				return []Cursor{{Height: 100, Hash: hd(100).Hash}, {Height: 155, Hash: hd(155).Hash}, {Height: 100, Hash: hd(100).Hash}}, nil
			}
			if pass, e := f.Begin(ctx, load); pass.Source != nil || !errors.Is(e, ErrSourceBehind) || f.Status().ActiveSource != "none" || f.Status().RecoveryState != "cooldown" {
				t.Fatal(pass, e, f.Status())
			}
			if strings.Join(r.methods, ",") != "finalized" {
				t.Fatal("behind source must not be admitted", r.methods)
			}
			if f.Status().RetryAt.Sub(*clock) != 5*time.Second {
				t.Fatal("short classification of catchup", f.Status())
			}
			*clock = clock.Add(6 * time.Second)
			r.head = 156
			pass, e := f.Begin(ctx, load)
			if e != nil || pass.Lane != SourceReserve || pass.Head.Height != 156 || calls != 2 {
				t.Fatal(pass, e, calls)
			}
			if got := strings.Join(r.methods, ","); got != "finalized,finalized,header:155,header:100" {
				t.Fatal(got)
			}
			f.Finish(pass, nil)
			if f.Status().ActiveSource != SourceReserve || len(p.methods) != 1 {
				t.Fatal("primary hammered during Retry-After", f.Status(), p.methods)
			}
		})
	}
}

func TestQualificationHoldsWrongChainOrLaterAnchorMismatch(t *testing.T) {
	for _, mode := range []string{"wrong chain", "later anchor mismatch", "ambiguous saved hash"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			f, p, r, clock := failoverLanes(t)
			p.finalErr = ErrUnavailable
			r.head = 200
			anchors := []Cursor{{Height: 91, Hash: hd(91).Hash}, {Height: 155, Hash: hd(155).Hash}}
			switch mode {
			case "wrong chain":
				r.finalErr = ErrWrongChain
			case "later anchor mismatch":
				r.badHeight = 155
			case "ambiguous saved hash":
				anchors = append(anchors, Cursor{Height: 155, Hash: hd(156).Hash})
			}
			load := func(context.Context) ([]Cursor, error) { return anchors, nil }
			if pin, e := f.Begin(ctx, load); pin.Source != nil || !errors.Is(e, ErrSourceHold) || f.Status().RecoveryState != "hold" {
				t.Fatal(pin, e, f.Status())
			}
			before := len(p.methods) + len(r.methods)
			*clock = clock.Add(2 * time.Hour)
			p.finalErr = nil
			r.finalErr = nil
			r.badHeight = 0
			if mode == "ambiguous saved hash" {
				if pin, e := f.Begin(ctx, load); pin.Source != nil || !errors.Is(e, ErrSourceHold) || len(p.methods)+len(r.methods) != before {
					t.Fatal("invalid PG anchor set not held", pin, e)
				}
			} else {
				if f.Status().HeldSource != SourceReserve {
					t.Fatal("rejected source not identified", f.Status())
				}
				p.head = 200
				rBefore := len(r.methods)
				pin, e := f.Begin(ctx, load)
				if e != nil || pin.Lane != SourcePrimary || len(r.methods) != rBefore {
					t.Fatal("known primary didn't recover against anchors or tried held reserve again", pin, e, r.methods)
				}
				f.Finish(pin, nil)
				if f.Status().RecoveryState != "ready" || f.Status().HeldSource != SourceReserve {
					t.Fatal("held reserve warning lost on safe recovery", f.Status())
				}
			}
			for _, m := range append(p.methods, r.methods...) {
				if m == "logs" || m == "receipt" {
					t.Fatal("unsafe provider fed scanner", m)
				}
			}
		})
	}
}

func TestUnknownStoreErrorAndStaleCommitNeverRotate(t *testing.T) {
	ctx := context.Background()
	f, p, r, _ := failoverLanes(t)
	load := func(context.Context) ([]Cursor, error) { return []Cursor{{Height: 17, Hash: hd(17).Hash}}, nil }
	established, err := f.Begin(ctx, load)
	if err != nil || !established.NewAdmission {
		t.Fatal(established, err)
	}
	f.Finish(established, nil)
	before, _ := f.Begin(ctx, load)
	if _, err := f.Begin(ctx, load); !errors.Is(err, ErrUnavailable) {
		t.Fatal("two passes active")
	}
	f.Finish(before, errors.New("pg commit acknowledgement unavailable"))
	if f.Status().RecoveryState != "blocked" {
		t.Fatal(f.Status())
	}
	after, e := f.Begin(ctx, load)
	if e != nil || after.Lane != SourcePrimary {
		t.Fatal(after, e)
	}
	f.Finish(before, ErrFinality) // invalid outdated lease cannot stop another pass
	f.Finish(after, ErrStale)
	if f.Status().RecoveryState != "ready" || len(r.methods) != 0 || strings.Join(p.methods, ",") != "finalized,header:17,finalized,finalized" {
		t.Fatal(f.Status(), p.methods, r.methods)
	}
}

func Test429And503PreserveRetryAfterWithoutExtraRequests(t *testing.T) {
	for _, caseData := range []struct {
		status, sec int
		daily       bool
	}{{429, 90, false}, {503, 120, false}, {200, 360, true}} {
		t.Run(fmt.Sprint(caseData.status), func(t *testing.T) {
			calls := 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				calls++
				var call struct{ Method string }
				_ = json.NewDecoder(req.Body).Decode(&call)
				if call.Method != "eth_chainId" {
					t.Error("failed endpoint should stop at first method", call.Method)
				}
				w.Header().Set("Retry-After", fmt.Sprint(caseData.sec))
				w.WriteHeader(caseData.status)
				if caseData.daily {
					fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"Daily request limit hit private-provider-detail"}}`)
				}
			}))
			defer s.Close()
			h, e := NewHTTP(s.URL, 100)
			if e != nil {
				t.Fatal(e)
			}
			defer h.Close()
			fake := &laneFake{head: 200, now: time.Now(), finalErr: ErrUnavailable}
			f, e := NewFailover(h, fake)
			if e != nil {
				t.Fatal(e)
			}
			now := time.Now()
			f.now = func() time.Time { return now }
			load := func(context.Context) ([]Cursor, error) { return nil, nil }
			_, e = f.Begin(context.Background(), load)
			var rate *rpcCooldownError
			if !errors.As(e, &rate) || rate.after != time.Duration(caseData.sec)*time.Second || strings.Contains(e.Error(), "private-provider-detail") {
				t.Fatal("lost Retry-After or leaked details", e)
			}
			for i := 0; i < 4; i++ {
				now = now.Add(2 * time.Second)
				_, _ = f.Begin(context.Background(), load)
			}
			if calls != 1 {
				t.Fatal("rapid retries during provider cooldown", calls)
			}
		})
	}
}

func TestTrustedIncidentsStayHeldNotFailover(t *testing.T) {
	f, _, r, _ := failoverLanes(t)
	ctx := context.Background()
	load := func(context.Context) ([]Cursor, error) { return nil, nil }
	pass, e := f.Begin(ctx, load)
	if e != nil {
		t.Fatal(e)
	}
	f.Finish(pass, ErrFinality)
	if _, e = f.Begin(ctx, load); !errors.Is(e, ErrSourceHold) || !errors.Is(e, ErrFinality) || len(r.methods) != 0 {
		t.Fatal("existing scanner incident was hidden by switch", e, r.methods)
	}
}

func TestNeverSamplesOversizedDurableAnchorSet(t *testing.T) {
	f, p, r, _ := failoverLanes(t)
	load := func(context.Context) ([]Cursor, error) {
		var tooMany []Cursor
		for i := uint64(1); i <= maxFailoverAnchors+1; i++ {
			tooMany = append(tooMany, Cursor{Height: i, Hash: hd(i).Hash})
		}
		return tooMany, nil
	}
	if _, err := f.Begin(context.Background(), load); !errors.Is(err, ErrSourceHold) || !errors.Is(err, ErrCursor) || len(p.methods)+len(r.methods) != 0 {
		t.Fatal("oversized anchors were sampled", err, p.methods, r.methods)
	}
}

func TestMalformedTransportDoesNotBecomeGlobalTrustIncident(t *testing.T) {
	f, p, r, _ := failoverLanes(t)
	p.finalErr = ErrInvalid // incomplete JSON, not a known conflicting chain/hash
	load := func(context.Context) ([]Cursor, error) { return []Cursor{{Height: 90, Hash: hd(90).Hash}}, nil }
	pass, err := f.Begin(context.Background(), load)
	if err != nil || pass.Lane != SourceReserve || f.Status().HeldSource != "" || strings.Join(r.methods, ",") != "finalized,header:90" {
		t.Fatal(pass, err, f.Status(), r.methods)
	}
	f.Finish(pass, nil)
}

func TestFailedActivePassPrefersAlternateEvenAfterCooldown(t *testing.T) {
	ctx := context.Background()
	f, p, r, clock := failoverLanes(t)
	load := func(context.Context) ([]Cursor, error) { return []Cursor{{Height: 17, Hash: hd(17).Hash}}, nil }
	exercise := func(fail, want string, failing *laneFake) {
		t.Helper()
		pass, err := f.Begin(ctx, load)
		if err != nil || pass.Lane != fail {
			t.Fatal("initial active provider", pass, err)
		}
		f.Finish(pass, nil)
		pass, err = f.Begin(ctx, load)
		if err != nil || pass.Lane != fail {
			t.Fatal("metadata still succeeds on failing scan lane", pass, err)
		}
		f.Finish(pass, ErrUnavailable)
		*clock = clock.Add(time.Minute)
		before := len(failing.methods)
		pass, err = f.Begin(ctx, load)
		if err != nil || pass.Lane != want || len(failing.methods) != before {
			t.Fatal("alternate was starved after expired cooldown", pass, err, failing.methods)
		}
		f.Finish(pass, nil)
	}
	exercise(SourcePrimary, SourceReserve, p)
	exercise(SourceReserve, SourcePrimary, r)
}

func TestActiveDurableConflictReachesScannerHalt(t *testing.T) {
	ctx := context.Background()
	f, p, r, _ := failoverLanes(t)
	disk := &mem{cur: []Cursor{{Recipient: a, Height: 100, Hash: hd(100).Hash}}}
	scan := &Scanner{Store: disk, MaxBlocks: 32, GroupSize: 8}
	load := func(ctx context.Context) ([]Cursor, error) { return disk.Snapshot(ctx) }
	step := func() {
		pass, e := f.Begin(ctx, load)
		if e != nil || pass.Lane != SourcePrimary {
			t.Fatal("active pass shouldn't hide durable comparison", pass, e)
		}
		scan.Source = confirmedSource{Source: pass.Source, head: pass.Head}
		_, e = scan.Step(ctx)
		f.Finish(pass, e)
	}
	step()
	p.badHeight = 100
	p.changeFinalized = true
	step()
	if !disk.halted || f.Status().RecoveryState != "hold" || len(r.methods) != 0 {
		t.Fatal("established incident was hidden or switched away", disk.halted, f.Status(), r.methods)
	}
}

func TestShortOrZeroRetryAfterUnlikeMissingDefault(t *testing.T) {
	for _, tc := range []struct {
		hint     string
		wait     time.Duration
		explicit bool
	}{
		{"2", 2 * time.Second, true}, {"0", 0, true}, {"", 40 * time.Second, false}, {"tomorrow", 40 * time.Second, false},
	} {
		t.Run("hint="+tc.hint, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if tc.hint != "" {
					w.Header().Set("Retry-After", tc.hint)
				}
				w.WriteHeader(429)
			}))
			defer s.Close()
			h, err := NewHTTP(s.URL, 100)
			if err != nil {
				t.Fatal(err)
			}
			defer h.Close()
			_, err = h.Finalized(context.Background())
			var rate *rpcCooldownError
			got, ok := providerRetryDelay(err, 1)
			if !ok || got != tc.wait || !errors.As(err, &rate) || rate.explicit != tc.explicit {
				t.Fatal("durable retry hint confused", tc, got, err)
			}
			f, _, _, clock := failoverLanes(t)
			f.cool(0, err)
			if d := f.lanes[0].retryAt.Sub(*clock); d != tc.wait {
				t.Fatal("selector changed provider retry delay", d, tc.wait)
			}
			again, _ := providerRetryDelay(err, 2)
			if tc.explicit && again != got || !tc.explicit && again != 80*time.Second {
				t.Fatal("unexpected second-attempt delay", again)
			}
		})
	}
}

func TestChangedEstablishedTipFlagRepeatsIfDurableCheckFailed(t *testing.T) {
	ctx := context.Background()
	f, p, r, _ := failoverLanes(t)
	load := func(context.Context) ([]Cursor, error) { return []Cursor{{Height: 90, Hash: hd(90).Hash}}, nil }
	pass, err := f.Begin(ctx, load)
	if err != nil || pass.Lane != SourcePrimary || pass.ChangedFinalizedTip {
		t.Fatal(pass, err)
	}
	f.Finish(pass, nil)
	p.changeFinalized = true
	pass, err = f.Begin(ctx, load)
	if err != nil || !pass.ChangedFinalizedTip {
		t.Fatal("missing established tip change", pass, err)
	}
	f.Finish(pass, errors.New("temporary PG error"))
	pass, err = f.Begin(ctx, load)
	if err != nil || !pass.ChangedFinalizedTip || len(r.methods) != 0 {
		t.Fatal("PG error suppressed durable tip check", pass, err, r.methods)
	}
	f.Finish(pass, ErrFinality)
	if f.Status().RecoveryState != "hold" {
		t.Fatal(f.Status())
	}
}
