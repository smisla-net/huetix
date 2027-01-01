package scanner

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
)

type indexRetryTestSource struct {
	fake
	queries []alignmentQuery
	nextErr error
}

func (s *indexRetryTestSource) Logs(_ context.Context, lo, hi uint64, recipients []string) ([]Log, error) {
	s.queries = append(s.queries, alignmentQuery{lo, hi, slices.Clone(recipients)})
	if slices.Contains(recipients, b) && s.nextErr != nil {
		return nil, s.nextErr
	}
	return []Log{}, nil
}

func checkPGUSDTIndexRetry(t *testing.T, ctx context.Context, db *sql.DB) {
	for _, tc := range []struct {
		name  string
		fault error
	}{
		{"full retry despite moving finalized head", nil},
		{"later range-limit releases width without committing a prefix", ErrRange},
		{"429 during retained range uses ordinary cooldown", &rpcCooldownError{http429: true}},
		{"changed cohort discards hint", ErrStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec := alignmentFixture(t, ctx, db)
			exec(`UPDATE huetix_m0.scan_cursors SET height=10,block_hash=$1`, hd(10).Hash)
			p := PGStore{DB: db}
			rpc := &indexRetryTestSource{fake: fake{end: 14}, nextErr: errLogIndexRetriesExhausted}
			s := &Scanner{Source: rpc, Store: p, MaxBlocks: 64, GroupSize: 1, retryWorkspaceIndex: true}
			assertPass := func(advanced bool, wantErr error, end, gapEnd uint64, recipients ...string) {
				t.Helper()
				rpc.queries = nil
				ok, err := s.Step(ctx)
				if ok != advanced || !errors.Is(err, wantErr) || len(rpc.queries) != len(recipients) || s.learned.Load() != 0 {
					t.Fatalf("advanced=%v err=%v logs=%+v learned=%d", ok, err, rpc.queries, s.learned.Load())
				}
				for i, q := range rpc.queries {
					if q.from != 11 || q.to != end || !slices.Equal(q.recipients, []string{recipients[i]}) {
						t.Fatalf("unexpected range or cohort: %+v", q)
					}
				}
				var savedEnd uint64
				if err := db.QueryRowContext(ctx, `SELECT COALESCE(gap_to,0) FROM huetix_m0.scan_cursors WHERE recipient=$1`, b).Scan(&savedEnd); err != nil || savedEnd != gapEnd {
					t.Fatal("durable gap end", savedEnd, gapEnd, err)
				}
			}
			c := "0xcccccccccccccccccccccccccccccccccccccccc"
			assertPass(false, ErrUnavailable, 14, 14, a, b)
			assertAlignmentCursor(t, ctx, db, a, 10, hd(10).Hash, false)
			rpc.end, rpc.nextErr = 16, tc.fault
			switch tc.fault {
			case nil:
				rpc.end = 13
				assertPass(false, ErrUnavailable, 14, 14)
				rpc.end, rpc.nextErr = 16, errLogIndexRetriesExhausted
				assertPass(false, ErrUnavailable, 14, 14, a, b)
				rpc.end, rpc.nextErr = 17, nil
				assertPass(true, nil, 14, 0, a, b, c)
				assertAlignmentCursor(t, ctx, db, b, 14, hd(14).Hash, false)
			case ErrRange:
				assertPass(false, ErrRange, 14, 14, a, b)
				assertAlignmentCursor(t, ctx, db, a, 10, hd(10).Hash, false)
				rpc.end, rpc.nextErr = 17, errLogIndexRetriesExhausted
				assertPass(false, ErrUnavailable, 17, 17, a, b)
				rpc.end, rpc.nextErr = 18, nil
				assertPass(true, nil, 18, 0, a, b, c)
			case ErrStale:
				if err := p.CommitRange(ctx, []Cursor{{a, 10, hd(10).Hash}}, hd(11), nil); err != nil {
					t.Fatal(err)
				}
				rpc.nextErr = nil
				assertPass(true, nil, 11, 0, b, c)
			default:
				assertPass(false, tc.fault, 14, 14, a, b)
				rpc.end, rpc.nextErr = 17, nil
				assertPass(true, nil, 17, 0, a, b, c)
			}
		})
	}
}
