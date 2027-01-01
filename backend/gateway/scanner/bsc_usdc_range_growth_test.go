package scanner

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

type usdcRangeRequest struct {
	lo, hi    uint64
	recipient string
}

type usdcRangeTestSource struct {
	fake
	requested []usdcRangeRequest
	rejected  Log
	nextErr   error
}

func (s *usdcRangeTestSource) LogsForTokens(_ context.Context, lo, hi uint64, recipients []string, scope TokenScope) ([]Log, error) {
	if scope != USDCOnly || len(recipients) != 1 {
		return nil, ErrInvalid
	}
	to := recipients[0]
	s.requested = append(s.requested, usdcRangeRequest{lo, hi, to})
	if s.nextErr != nil {
		err := s.nextErr
		s.nextErr = nil
		return nil, err
	}
	if hi-lo+1 > s.cap {
		// The first group responded to this probe. A later group refuses
		// it, so the observer must discard the first group's response.
		if to == a && s.rejected.Number == hexQ(hi) {
			return []Log{s.rejected}, nil
		}
		return nil, ErrRange
	}
	logs := []Log{}
	for _, log := range s.table {
		height, _ := quantity(log.Number)
		if lo <= height && height <= hi && log.Topics[2] == "0x"+strings.Repeat("0", 24)+to[2:] {
			logs = append(logs, log)
		}
	}
	return logs, nil
}

type usdcRangeTestStore struct {
	usdtRangeTestStore
	commitErr         error
	commitBeforeError bool
}

func (m *usdcRangeTestStore) SupportsTokenScope(scope TokenScope) bool { return scope == USDCOnly }
func (m *usdcRangeTestStore) CommitRange(ctx context.Context, cs []Cursor, h Header, events []Event) error {
	if m.commitErr != nil {
		if m.commitBeforeError {
			_ = m.usdtRangeTestStore.CommitRange(ctx, cs, h, events)
		}
		return m.commitErr
	}
	return m.usdtRangeTestStore.CommitRange(ctx, cs, h, events)
}

func TestWorkspaceUSDCRangeRecovery(t *testing.T) {
	for _, scenario := range []string{"temporary cap", "permanent cap", "HTTP 429", "stale CAS", "SQL failure", "unknown commit", "unsettled pass", "ordinary USDC"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			base := time.Unix(1700000000, 0)
			now := base
			event := logAt(21, 5, a)
			event.Address = USDC
			rejected := logAt(24, 5, a)
			rejected.Address = USDC
			src := &usdcRangeTestSource{fake: fake{
				end: 1000, cap: 2, table: []Log{event},
				receipt: Receipt{Tx: txh, BlockHash: hd(21).Hash, Number: hexQ(21), TxIndex: "0x2", Status: "0x1", Logs: []Log{event}},
			}}
			db := &usdcRangeTestStore{}
			db.cur = []Cursor{{a, 10, hd(10).Hash}, {b, 10, hd(10).Hash}}
			scan := &Scanner{Source: src, Store: db, TokenScope: USDCOnly, MaxBlocks: 64, GroupSize: 1}
			if scenario != "ordinary USDC" {
				scan.EnableWorkspaceUSDCRangeGrowth()
				scan.workspaceUSDCRangeGrowth.now = func() time.Time { return now }
			}

			step := func(sec int, accepted bool, wantErr error, wantCap uint64, want ...usdcRangeRequest) {
				t.Helper()
				now = base.Add(time.Duration(sec) * time.Second)
				src.requested = nil
				oldWidth := scan.learned.Load()
				before := slices.Clone(db.cur)
				ok, err := scan.Step(ctx)
				if !errors.Is(err, wantErr) || ok != (wantErr == nil) {
					t.Fatalf("pass at %ds: advanced=%v err=%v, want err=%v", sec, ok, err, wantErr)
				}
				if err != nil && !db.commitBeforeError && !slices.Equal(db.cur, before) {
					t.Fatalf("pass at %ds changed durable cursor after failure", sec)
				}
				if oldWidth > 0 && scan.learned.Load() > oldWidth {
					t.Fatalf("pass at %ds promoted width before the worker accepted it", sec)
				}
				scan.FinishWorkspaceUSDCRangeGrowth(accepted)
				if scan.learned.Load() != wantCap || (len(want) > 0 && !slices.Equal(src.requested, want)) {
					t.Fatalf("pass at %ds: learned=%d requests=%v, want %d %v", sec, scan.learned.Load(), src.requested, wantCap, want)
				}
			}

			step(0, true, nil, 2)
			if scenario != "permanent cap" {
				src.cap = 64
			}
			step(1, true, nil, 2)
			step(11, true, nil, 2)
			step(21, true, nil, 2)
			step(30, true, nil, 2)
			probe := []usdcRangeRequest{{21, 24, a}, {21, 24, b}}
			old := []usdcRangeRequest{{21, 22, a}, {21, 22, b}}
			switch scenario {
			case "permanent cap":
				src.rejected = rejected
				step(31, true, nil, 2, append(probe, old...)...)
				step(32, true, nil, 2, usdcRangeRequest{23, 24, a}, usdcRangeRequest{23, 24, b})
			case "HTTP 429":
				src.nextErr = &rpcCooldownError{http429: true}
				step(31, false, ErrUnavailable, 2, probe[0])
				step(32, true, nil, 2, old...)
			case "stale CAS", "SQL failure", "unknown commit":
				db.commitErr = map[string]error{
					"stale CAS": ErrStale, "SQL failure": errors.New("fixture SQL failure"),
					"unknown commit": errors.New("fixture commit acknowledgement lost"),
				}[scenario]
				db.commitBeforeError = scenario == "unknown commit"
				step(31, false, db.commitErr, 2, probe...)
				db.commitErr = nil
				if db.commitBeforeError {
					step(32, true, nil, 2, usdcRangeRequest{25, 26, a}, usdcRangeRequest{25, 26, b})
				} else {
					step(32, true, nil, 2, old...)
				}
			case "unsettled pass":
				step(31, false, nil, 2, probe...)
				step(32, true, nil, 2, usdcRangeRequest{25, 26, a}, usdcRangeRequest{25, 26, b})
			case "ordinary USDC":
				step(31, true, nil, 2, old...)
			case "temporary cap":
				step(31, true, nil, 4, probe...)
				step(32, true, nil, 4, usdcRangeRequest{25, 28, a}, usdcRangeRequest{25, 28, b})
				// Each expansion earns its own interval, up to the configured width.
				for sec, width := 31, uint64(4); width < 64; sec, width = sec+30, width*2 {
					step(sec+10, true, nil, width)
					step(sec+20, true, nil, width)
					step(sec+29, true, nil, width)
					step(sec+30, true, nil, width*2)
				}
				step(180, true, nil, 64)
			}
			next := uint64(11)
			for i, start := range db.start {
				if start != next || db.end[i] < start || db.end[i]-start+1 > 64 {
					t.Fatalf("noncontiguous or oversized committed range %d: %d..%d, want start %d", i, start, db.end[i], next)
				}
				next = db.end[i] + 1
			}
			if db.cur[0].Height+1 != next || db.cur[1].Height+1 != next ||
				len(db.evs) != 1 || db.evs[0].Contract != USDC || db.evs[0].TxHash != txh ||
				db.evs[0].RawAmount != "123" || db.evs[0].Recipient != a ||
				!slices.Equal(db.evs[0].Topics, event.Topics) {
				t.Fatalf("unexpected saved cursors or events: %+v %+v", db.cur, db.evs)
			}
		})
	}
}
