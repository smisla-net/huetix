package scanner

import (
	"context"
	"errors"
	"testing"
	"time"
)

type historyTestSource struct {
	*fake
	changeHeader func(Header) Header
	parentErr    error
}

func (s historyTestSource) Header(ctx context.Context, n uint64) (Header, error) {
	if n == 10 && s.parentErr != nil {
		return Header{}, s.parentErr
	}
	h, err := s.fake.Header(ctx, n)
	if s.changeHeader != nil {
		h = s.changeHeader(h)
	}
	return h, err
}

type historyTestStore struct {
	*mem
	gapErr error
	gapEnd uint64
}

func (s *historyTestStore) Gap(_ context.Context, _ []Cursor, end uint64, err error) error {
	s.gapEnd, s.gapErr = end, err
	return nil
}
func (s *historyTestStore) commitAdmissionRange(ctx context.Context, cs []Cursor, h Header, events []Event) error {
	return s.CommitRange(ctx, cs, h, events)
}
func (s *historyTestStore) RegisterNew(context.Context, Header) error { return nil }

func TestUSDTSourceHistoryAgeCutoff(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		limit, head, max, gapEnd uint64
		want                     error
		queries, commits         int
		admission                bool
		change                   func(Header) Header
		parentErr                error
	}{
		{name: "legacy can scan aged empty", head: 12, max: 2, queries: 1, commits: 1},
		{name: "inclusive threshold", limit: 2, head: 12, max: 2, queries: 1, commits: 1},
		{name: "first old block blocked before logs including narrowed window", limit: 1, head: 100, max: 8, gapEnd: 18, want: ErrSourceHistory},
		{name: "cold admission persists only the configured history gap", limit: 1, head: 12, max: 2, gapEnd: 12, want: ErrSourceHistory, admission: true},
		{name: "caught-up source has no range", limit: 1, head: 10, max: 1},
		{name: "backward finalized cannot scan", limit: 1, head: 9, max: 1, gapEnd: 10, want: ErrUnavailable},
		{name: "unavailable parent fails closed", limit: 1, head: 12, max: 1, gapEnd: 10, want: ErrUnavailable, parentErr: ErrUnavailable},
		{name: "zero parent timestamp fails closed", limit: 3, head: 12, max: 1, gapEnd: 11, want: ErrInvalid, change: func(h Header) Header {
			if h.Height == 10 {
				h.Time = 0
			}
			return h
		}},
		{name: "backward time cannot underflow", limit: 3, head: 12, max: 1, gapEnd: 11, want: ErrInvalid, change: func(h Header) Header {
			if h.Height == 10 {
				h.Time = hd(13).Time
			}
			return h
		}},
		{name: "invalid candidate timestamps do not persist a gap", limit: 3, head: 12, max: 1, want: ErrInvalid, admission: true, change: func(h Header) Header {
			if h.Height == 10 {
				h.Time = 0
			}
			return h
		}},
		{name: "invalid end contradicts pinned time", limit: 2, head: 12, max: 2, gapEnd: 12, want: ErrInvalid, queries: 1, change: func(h Header) Header {
			if h.Height == 12 {
				h.Time--
			}
			return h
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, m, s := fixture()
			f.end, f.table = tc.head, []Log{}
			s.historyMaxAgeSeconds, s.MaxBlocks = tc.limit, tc.max
			src := historyTestSource{fake: f, changeHeader: tc.change, parentErr: tc.parentErr}
			store := &historyTestStore{mem: m}
			var advanced bool
			var err error
			if tc.admission {
				advanced, err = runPinnedRange(t.Context(), s, src, hd(tc.head), store, PinnedPass{NewAdmission: true, admissionAnchors: m.cur})
			} else {
				s.Source, s.Store = src, store
				advanced, err = s.Step(t.Context())
			}
			if !errors.Is(err, tc.want) || advanced != (tc.commits > 0) || f.queries != tc.queries || m.commits != tc.commits || m.halted {
				t.Fatalf("unexpected range outcome: advanced=%v err=%v logs=%d commits=%d halted=%v", advanced, err, f.queries, m.commits, m.halted)
			}
			if store.gapEnd != tc.gapEnd || tc.gapEnd == 0 && store.gapErr != nil || tc.gapEnd > 0 && !errors.Is(store.gapErr, tc.want) {
				t.Fatalf("unexpected gap end or reason: %d %v", store.gapEnd, store.gapErr)
			}
			if tc.commits == 0 && (m.cur[0].Height != 10 || m.cur[0].Hash != hd(10).Hash || m.cur[1].Height != 10 || len(m.evs) != 0) {
				t.Fatal("rejected history range moved records")
			}
		})
	}
}

func TestUSDTSourceHistoryDoesNotSkipOldestDistinctCohort(t *testing.T) {
	f := &fake{end: 50, table: []Log{}}
	last := Cursor{Recipient: b, Height: 49, Hash: hd(49).Hash}
	rows := &historyDistinctStore{oldest: Cursor{Recipient: a, Height: 10, Hash: hd(10).Hash}, newer: last}
	s := &Scanner{Source: f, Store: rows, MaxBlocks: 8, GroupSize: 1, historyMaxAgeSeconds: 5}
	ok, err := s.Step(t.Context())
	if ok || !errors.Is(err, ErrSourceHistory) || rows.gapped != rows.oldest || rows.newer != last || rows.committed != 0 || f.queries != 0 {
		t.Fatalf("oldest cohort was skipped or younger cohort was modified: %v %v %+v", ok, err, rows)
	}
}

type historyDistinctStore struct {
	oldest, newer, gapped Cursor
	committed             int
}

func (s *historyDistinctStore) Snapshot(context.Context) ([]Cursor, error) {
	return []Cursor{s.oldest}, nil
}
func (s *historyDistinctStore) CommitRange(context.Context, []Cursor, Header, []Event) error {
	s.committed++
	return nil
}
func (s *historyDistinctStore) Gap(_ context.Context, rows []Cursor, _ uint64, _ error) error {
	s.gapped = rows[0]
	return nil
}

func TestHistoryBudgetNeverUsesUnfreshFinalizedSource(t *testing.T) {
	now := time.Unix(1800000000, 0)
	for _, at := range []time.Time{time.Unix(0, 0), now.Add(31 * time.Second), now.Add(-121 * time.Second)} {
		t.Run(at.Format(time.RFC3339), func(t *testing.T) {
			primary := &laneFake{now: at, head: 12}
			reserve := &laneFake{now: now, head: 12}
			f, err := NewFailover(primary, reserve)
			if err != nil {
				t.Fatal(err)
			}
			f.now = func() time.Time { return now }
			pass, err := f.Begin(t.Context(), func(context.Context) ([]Cursor, error) {
				return []Cursor{{Recipient: a, Height: 10, Hash: hd(10).Hash}}, nil
			})
			if err != nil || pass.Lane != SourceReserve || !pass.NewAdmission || len(primary.methods) != 1 || len(primary.ranges) != 0 {
				t.Fatalf("stale/future finalized entered scan: %+v %v %v", pass, err, primary.methods)
			}
		})
	}
}
