package utxo

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/btcsource"
	"github.com/smisla-net/huetix/backend/gateway/ltcsource"
)

// Keep the saved tip fixed. A successful poll must revalidate that checkpoint
// even when no new block was mined during the disagreement.
type returningTip struct {
	scanReader
	start time.Time
	polls []time.Duration
}

func (s *returningTip) Position(context.Context) (btcsource.Position, error) {
	at := time.Since(s.start)
	s.polls = append(s.polls, at)
	if len(s.polls) > 4 {
		panic("unexpected extra poll")
	}
	if at >= time.Minute && at < 3*time.Minute {
		if s.network == "litecoin:main" {
			return btcsource.Position{}, ltcsource.ErrChainChanged
		}
		return btcsource.Position{}, btcsource.ErrChainChanged
	}
	return btcsource.Position{Network: s.network, TipHeight: 100, HeaderHeight: 100, TipHash: strings.Repeat("a", 64)}, nil
}

// Extend the existing failure fixture only for a locked, same-height refresh
// with no invoice candidates. This exercises Rail.Run, not PostgreSQL.
type refreshCursor struct {
	scanCursor
	network                  string
	checked, locked, pending bool
	commits, lookups         int
}

func (c *refreshCursor) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *refreshCursor) Begin() (driver.Tx, error)                    { return c, nil }
func (c *refreshCursor) Commit() error {
	if !c.pending || c.lookups != c.commits+1 {
		return errors.New("commit without a verified tip and a candidate check")
	}
	c.commits++
	c.checked, c.locked, c.pending = true, false, false
	return nil
}

func (c *refreshCursor) matches(a []driver.NamedValue) bool {
	return len(a) >= 3 && a[0].Value == c.network && a[1].Value == int64(100) && a[2].Value == strings.Repeat("a", 64)
}

func (c *refreshCursor) ExecContext(ctx context.Context, q string, a []driver.NamedValue) (driver.Result, error) {
	if !c.matches(a) || len(a) != 3 || c.locked || c.pending {
		return nil, errors.New("unexpected cursor write")
	}
	result, err := c.scanCursor.ExecContext(ctx, q, a)
	if err == nil {
		c.checked = false
	}
	return result, err
}

func (c *refreshCursor) QueryContext(ctx context.Context, q string, a []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.HasPrefix(q, "SELECT height,hash,incident FROM huetix_utxo.cursor") && len(a) == 1 && a[0].Value == c.network:
		return c.scanCursor.QueryContext(ctx, q, a)
	case strings.HasSuffix(q, "AND NOT incident FOR UPDATE") && c.matches(a) && len(a) == 3 && !c.locked:
		c.locked = true
	case strings.HasPrefix(q, "UPDATE huetix_utxo.cursor c SET") && strings.Contains(q, "RETURNING c.checked_at IS NOT NULL") &&
		c.matches(a) && len(a) == 4 && a[3].Value == true && c.locked && !c.pending:
		c.pending = true
	case strings.HasPrefix(q, "SELECT i.project_id,i.trade_id,") && len(a) == 2 && a[0].Value == c.network && a[1].Value == int64(100) && c.pending:
		c.lookups++
		return &cursorRow{read: true}, nil
	default:
		return nil, errors.New("unexpected scanner query")
	}
	return new(refreshTrue), nil
}

type refreshTrue bool

func (*refreshTrue) Columns() []string { return []string{"ok"} }
func (*refreshTrue) Close() error      { return nil }
func (r *refreshTrue) Next(v []driver.Value) error {
	if *r {
		return io.EOF
	}
	*r, v[0] = true, true
	return nil
}

func TestScannerResumesOnAgreedTip(t *testing.T) {
	for _, network := range []string{"bitcoin:main", "litecoin:main"} {
		t.Run(network, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := &refreshCursor{network: network}
				db := sql.OpenDB(c)
				defer db.Close()
				src := &returningTip{scanReader: scanReader{network: network}, start: time.Now()}
				r := &Rail{network: network, db: db, source: src}

				// Run the same scanner through four virtual polls. The tip disagrees
				// for two full minutes, then both sources return to the saved hash.
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute+time.Second)
				defer cancel()
				reports := 0
				r.Run(ctx, func(err error) {
					reports++
					if ScanFailureCode(err) != "position_chain_disagreement" || c.checked ||
						c.invalidations != reports || c.commits != 1 || c.lookups != 1 || c.locked || c.pending {
						t.Fatalf("report %d: code=%q checked=%t invalidations=%d commits=%d lookups=%d",
							reports, ScanFailureCode(err), c.checked, c.invalidations, c.commits, c.lookups)
					}
				})
				want := []time.Duration{0, time.Minute, 2 * time.Minute, 3 * time.Minute}
				if !slices.Equal(src.polls, want) || ctx.Err() != context.DeadlineExceeded {
					t.Fatalf("polls=%v, exit=%v", src.polls, ctx.Err())
				}
				if reports != 2 || c.invalidations != 2 || !c.checked || c.commits != 2 || c.lookups != 2 ||
					c.rollbacks != 0 || c.pending || c.locked {
					t.Fatalf("reports=%d invalidations=%d checked=%t commits=%d lookups=%d rollbacks=%d",
						reports, c.invalidations, c.checked, c.commits, c.lookups, c.rollbacks)
				}
			})
		})
	}
}

type recoveryPoll struct {
	at       time.Duration
	err      error
	blockErr error
	code     string
}

type scriptedTip struct {
	scanReader
	t     *testing.T
	start time.Time
	polls []recoveryPoll
	calls int
}

func (s *scriptedTip) Position(ctx context.Context) (btcsource.Position, error) {
	s.t.Helper()
	if s.calls == len(s.polls) {
		s.t.Fatal("unexpected extra position poll")
	}
	poll := s.polls[s.calls]
	s.calls++
	if at := time.Since(s.start); at != poll.at {
		s.t.Fatalf("poll %d at %v, want %v", s.calls, at, poll.at)
	}
	if poll.err != nil {
		return btcsource.Position{}, poll.err
	}
	if poll.blockErr != nil {
		return s.scanReader.Position(ctx)
	}
	return btcsource.Position{Network: s.network, TipHeight: 100, HeaderHeight: 100, TipHash: strings.Repeat("a", 64)}, nil
}

func (s *scriptedTip) ReadBlock(ctx context.Context, h uint64) (btcsource.Block, error) {
	if err := s.polls[s.calls-1].blockErr; err != nil {
		return btcsource.Block{}, err
	}
	return s.scanReader.ReadBlock(ctx, h)
}

type pinnedRecoverySource struct {
	Source
	public bool
}

func (s pinnedRecoverySource) ScanPublicPair() bool { return s.public }

type managedRecoverySource struct {
	Source
	t                  *testing.T
	acquired, released int
	public             bool
	wake               chan struct{}
}

func (s *managedRecoverySource) Acquire(context.Context) (Source, func(error), error) {
	s.t.Helper()
	if s.acquired != s.released {
		s.t.Fatal("new acquisition before releasing the previous poll")
	}
	s.acquired++
	return pinnedRecoverySource{Source: s.Source, public: s.public}, func(error) { s.released++ }, nil
}

func (s *managedRecoverySource) ScanWake() <-chan struct{} { return s.wake }

func runManagedRecovery(t *testing.T, network string, public, workspace bool, polls []recoveryPoll, onFailure func(context.CancelFunc, *managedRecoverySource)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		c := &refreshCursor{network: network}
		db := sql.OpenDB(c)
		defer db.Close()

		position := &scriptedTip{scanReader: scanReader{network: network}, t: t, start: time.Now(), polls: polls}
		source := &managedRecoverySource{Source: position, t: t, public: public, wake: make(chan struct{}, 1)}
		rail := &Rail{network: network, db: db, source: source, automatic: workspace}
		ctx, cancel := context.WithTimeout(t.Context(), polls[len(polls)-1].at+time.Second)
		defer cancel()
		reports := 0
		rail.Run(ctx, func(err error) {
			reports++
			poll := polls[position.calls-1]
			if got := ScanFailureCode(err); got != poll.code || c.checked || c.locked || c.pending ||
				c.invalidations != reports || c.commits != position.calls-reports || source.released != position.calls {
				t.Fatalf("poll %d code=%q, want %q, checked=%t, invalidations=%d, commits=%d, releases=%d",
					position.calls, got, poll.code, c.checked, c.invalidations, c.commits, source.released)
			}
			if onFailure != nil {
				onFailure(cancel, source)
			}
		})
		if ctx.Err() == context.Canceled && time.Since(position.start) != polls[len(polls)-1].at {
			t.Fatalf("scanner waited after cancellation until %v", time.Since(position.start))
		}
		last := polls[len(polls)-1]
		if position.calls != len(polls) || source.acquired != len(polls) || source.released != len(polls) ||
			c.invalidations != reports || c.commits != len(polls)-reports || c.lookups != c.commits ||
			c.locked || c.pending || c.checked != (last.err == nil && last.blockErr == nil) {
			t.Fatalf("polls=%d releases=%d/%d reports=%d invalidations=%d commits=%d lookups=%d checked=%t",
				position.calls, source.released, source.acquired, reports, c.invalidations, c.commits, c.lookups, c.checked)
		}
	})
}

func TestScannerPublicPositionEarlyRetryBudget(t *testing.T) {
	const second = time.Second
	for _, chain := range []struct {
		network string
		err     error
	}{
		{"bitcoin:main", btcsource.ErrChainChanged},
		{"litecoin:main", ltcsource.ErrChainChanged},
	} {
		t.Run(chain.network, func(t *testing.T) {
			disagree := func(at time.Duration) recoveryPoll {
				return recoveryPoll{at: at, err: chain.err, code: "position_chain_disagreement"}
			}
			runManagedRecovery(t, chain.network, true, true, []recoveryPoll{
				{at: 0},
				disagree(60 * second),
				{at: 75 * second},
				disagree(135 * second),
				disagree(195 * second),
				{at: 255 * second}, {at: 315 * second}, {at: 375 * second},
				{at: 435 * second}, {at: 495 * second}, {at: 555 * second},
				{at: 615 * second},
				disagree(675 * second),
				{at: 690 * second},
			}, nil)
		})
	}
}

func TestScannerPublicBitcoinDisconnectSharesEarlyRetryBudget(t *testing.T) {
	const second = time.Second
	runManagedRecovery(t, "bitcoin:main", true, true, []recoveryPoll{
		{at: 0},
		{at: 60 * second, err: btcsource.ErrPublicDisconnected, code: "position_connection_interrupted"},
		{at: 75 * second},
		{at: 135 * second, blockErr: btcsource.ErrPublicRawDisconnected, code: "block_connection_interrupted"},
		{at: 195 * second}, {at: 255 * second}, {at: 315 * second}, {at: 375 * second},
		{at: 435 * second}, {at: 495 * second}, {at: 555 * second}, {at: 615 * second},
		{at: 675 * second, blockErr: btcsource.ErrPublicRawDisconnected, code: "block_connection_interrupted"},
		{at: 690 * second},
		{at: 750 * second, err: btcsource.ErrChainChanged, code: "position_chain_disagreement"},
		{at: 810 * second},
	}, nil)
}

func TestScannerBitcoinAmbiguousFailuresKeepNormalRetry(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		blockErr error
		code     string
	}{
		{"unavailable position", btcsource.ErrUnavailable, nil, "position_unavailable"},
		{"rate limited position", btcsource.ErrPublicRateLimit, nil, "position_http_429"},
		{"busy position", btcsource.ErrPublicBusy, nil, "position_http_503"},
		{"timeout", context.DeadlineExceeded, nil, "position_timeout"},
		{"disconnected block anchor", nil, btcsource.ErrPublicDisconnected, "block_connection_interrupted"},
		{"invalid block", nil, btcsource.ErrInvalid, "block_invalid_response"},
		{"rate limited block", nil, btcsource.ErrPublicRateLimit, "block_http_429"},
		{"busy block", nil, btcsource.ErrPublicBusy, "block_http_503"},
		{"unavailable block", nil, btcsource.ErrUnavailable, "block_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runManagedRecovery(t, "bitcoin:main", true, true, []recoveryPoll{
				{at: 0},
				{at: time.Minute, err: tc.err, blockErr: tc.blockErr, code: tc.code},
				{at: 2 * time.Minute},
			}, nil)
		})
	}
}

func TestScannerOtherFailuresKeepNormalRetry(t *testing.T) {
	for _, tc := range []struct {
		name              string
		public, workspace bool
		err               error
		code              string
	}{
		{"429", true, true, ltcsource.ErrPublicRateLimit, "position_http_429"},
		{"503", true, true, ltcsource.ErrPublicBusy, "position_http_503"},
		{"provider pause", true, true, ltcsource.ErrPublicPaused, "position_retry_wait"},
		{"malformed", true, true, ltcsource.ErrInvalid, "position_invalid_response"},
		{"wrong network", true, true, ltcsource.ErrWrongChain, "position_wrong_network"},
		{"unavailable", true, true, ltcsource.ErrUnavailable, "position_unavailable"},
		{"timeout", true, true, context.DeadlineExceeded, "position_timeout"},
		{"custom Core", false, true, ltcsource.ErrChainChanged, "position_chain_disagreement"},
		{"outside Workspace", true, false, ltcsource.ErrChainChanged, "position_chain_disagreement"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runManagedRecovery(t, "litecoin:main", tc.public, tc.workspace, []recoveryPoll{
				{at: 0}, {at: time.Minute, err: tc.err, code: tc.code}, {at: 2 * time.Minute},
			}, nil)
		})
	}
	t.Run("no preceding healthy tip", func(t *testing.T) {
		runManagedRecovery(t, "litecoin:main", true, true, []recoveryPoll{
			{at: 0, err: ltcsource.ErrChainChanged, code: "position_chain_disagreement"}, {at: time.Minute},
		}, nil)
	})
	t.Run("earlier retry still disagrees", func(t *testing.T) {
		runManagedRecovery(t, "litecoin:main", true, true, []recoveryPoll{
			{at: 0}, {at: time.Minute, err: ltcsource.ErrChainChanged, code: "position_chain_disagreement"},
			{at: 75 * time.Second, err: ltcsource.ErrChainChanged, code: "position_chain_disagreement"}, {at: 135 * time.Second},
		}, nil)
	})
}

func TestScannerEarlyRetryAllowsCancellationAndSourceWake(t *testing.T) {
	disagree := recoveryPoll{at: time.Minute, err: btcsource.ErrChainChanged, code: "position_chain_disagreement"}
	runManagedRecovery(t, "bitcoin:main", true, true, []recoveryPoll{
		{at: 0}, disagree,
	}, func(cancel context.CancelFunc, _ *managedRecoverySource) {
		cancel()
	})
	runManagedRecovery(t, "bitcoin:main", true, true, []recoveryPoll{
		{at: 0}, disagree, {at: time.Minute},
	}, func(_ context.CancelFunc, source *managedRecoverySource) {
		source.public = false
		source.wake <- struct{}{}
	})
}
