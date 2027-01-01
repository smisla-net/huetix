package scanner

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

type usdtRangeTestSource struct {
	fake
	requested []uint64
	nextErr   error
}

func (s *usdtRangeTestSource) Logs(_ context.Context, lo, hi uint64, _ []string) ([]Log, error) {
	span := hi - lo + 1
	s.requested = append(s.requested, span)
	if s.nextErr != nil {
		err := s.nextErr
		s.nextErr = nil
		return nil, err
	}
	if s.cap > 0 && span > s.cap {
		return nil, ErrRange
	}
	out := []Log{}
	for _, log := range s.table {
		n, _ := quantity(log.Number)
		if lo <= n && n <= hi {
			out = append(out, log)
		}
	}
	return out, nil
}

type usdtRangeTestStore struct {
	mem
	start, end []uint64
	fail       bool
}

func (s *usdtRangeTestStore) CommitRange(ctx context.Context, cursors []Cursor, head Header, events []Event) error {
	if s.fail {
		return errors.New("test: commit unavailable")
	}
	s.start = append(s.start, cursors[0].Height+1)
	s.end = append(s.end, head.Height)
	return s.mem.CommitRange(ctx, cursors, head, events)
}

func TestBSCUSDTRangeGrowsAfterCleanCommittedProgress(t *testing.T) {
	for _, tc := range []struct {
		name      string
		enable    bool
		permanent bool
		rpcFault  bool
		dbFault   bool
		postFault bool
	}{
		{name: "temporary provider cap", enable: true},
		{name: "permanent provider cap", enable: true, permanent: true},
		{name: "429 does not promote or immediately retry", enable: true, rpcFault: true},
		{name: "failed commit does not promote", enable: true, dbFault: true},
		{name: "failed worker postflight does not promote", enable: true, postFault: true},
		{name: "ordinary Scanner without the worker policy", enable: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			base := time.Unix(1700000000, 0)
			now := base
			event := logAt(32, 2, a)
			rpc := &usdtRangeTestSource{fake: fake{
				end: 1000, cap: 4, table: []Log{event},
				receipt: Receipt{Tx: txh, BlockHash: hd(32).Hash, Number: hexQ(32), TxIndex: "0x2", Status: "0x1", Logs: []Log{event}},
			}}
			db := &usdtRangeTestStore{mem: mem{cur: []Cursor{{a, 10, hd(10).Hash}}}}
			s := &Scanner{Source: rpc, Store: db, MaxBlocks: 512, GroupSize: 32}
			if tc.enable {
				s.usdtRangeGrowth = newBSCUSDTRangeGrowth(64)
				s.usdtRangeGrowth.now = func() time.Time { return now }
			}
			pass := func(sec int, wantCap uint64, fail bool, expected ...uint64) {
				t.Helper()
				now = base.Add(time.Duration(sec) * time.Second)
				rpc.requested = nil
				oldCap := s.learned.Load()
				ok, err := s.Step(ctx)
				if fail != (err != nil) || ok == fail {
					t.Fatalf("pass at %ds: advanced=%v err=%v", sec, ok, err)
				}
				if oldCap > 0 && s.learned.Load() > oldCap {
					t.Fatal("the scanner promoted an unconfirmed worker pass")
				}
				s.finishUSDTGrowth(ok && err == nil && !(tc.postFault && sec == 31))
				if s.learned.Load() != wantCap || (expected != nil && !slices.Equal(rpc.requested, expected)) {
					t.Fatalf("pass at %ds: learned=%d requests=%v", sec, s.learned.Load(), rpc.requested)
				}
			}

			pass(0, 4, false)
			if !tc.permanent {
				rpc.cap = 512
			}
			pass(1, 4, false, 4)
			pass(11, 4, false, 4)
			pass(21, 4, false, 4)
			pass(30, 4, false, 4)
			switch {
			case tc.permanent:
				pass(31, 4, false, 8, 4)
				pass(32, 4, false, 4)
			case tc.rpcFault, tc.dbFault:
				if tc.rpcFault {
					rpc.nextErr = &rpcCooldownError{}
				}
				db.fail = tc.dbFault
				before := db.cur[0].Height
				pass(31, 4, true, 8)
				if db.cur[0].Height != before {
					t.Fatal("failed probe advanced the durable cursor")
				}
				db.fail = false
				pass(32, 4, false, 4)
			case tc.postFault:
				pass(31, 4, false, 8)
				pass(32, 4, false, 4)
			case tc.enable:
				pass(31, 8, false, 8)
				pass(32, 8, false, 8)
			default:
				pass(31, 4, false, 4)
			}
			next := uint64(11)
			for i, lo := range db.start {
				if lo != next || db.end[i] < lo || db.end[i]-lo+1 > 512 {
					t.Fatalf("noncontiguous/oversized committed range %d: %d..%d, want start %d", i, lo, db.end[i], next)
				}
				next = db.end[i] + 1
			}
			if db.cur[0].Height < 32 || len(db.evs) != 1 || db.evs[0].TxHash != txh || db.evs[0].RawAmount != "123" {
				t.Fatal("ordinary verified event was lost or repeated")
			}
		})
	}
}
