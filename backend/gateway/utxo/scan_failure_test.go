package utxo

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/btcsource"
	"github.com/smisla-net/huetix/backend/gateway/ltcsource"
)

func TestScanFailureCode(t *testing.T) {
	for _, tc := range []struct {
		cause error
		want  string
	}{
		{nil, "invalid_observation"},
		{context.DeadlineExceeded, "timeout"},
		{context.Canceled, "cancelled"},
		{btcsource.ErrPublicRateLimit, "http_429"},
		{ltcsource.ErrPublicRateLimit, "http_429"},
		{btcsource.ErrPublicBusy, "http_503"},
		{ltcsource.ErrPublicBusy, "http_503"},
		{ltcsource.ErrPublicPaused, "retry_wait"},
		{btcsource.ErrChainChanged, "chain_disagreement"},
		{ltcsource.ErrChainChanged, "chain_disagreement"},
		{ltcsource.ErrPublicTipHeight, "tip_height_disagreement"},
		{ltcsource.ErrPublicTipHash, "tip_hash_disagreement"},
		{btcsource.ErrPublicDisconnected, "connection_interrupted"},
		{btcsource.ErrPublicRawDisconnected, "connection_interrupted"},
		{ltcsource.ErrInvalid, "invalid_response"},
		{btcsource.ErrWrongChain, "wrong_network"},
		{ltcsource.ErrConfig, "configuration"},
		{btcsource.ErrUnavailable, "unavailable"},
		{ltcsource.ErrResponseLimit, "response_limit"},
		{errors.New("HTTP 429 on private.example"), "unknown"},
	} {
		cause := tc.cause
		if cause != nil {
			cause = fmt.Errorf("private.example/fixture: %w", cause)
		}
		err := rejectedRead("block", cause)
		if ScanFailureCode(err) != "block_"+tc.want || err.Error() != ErrChain.Error() ||
			!errors.Is(err, ErrChain) || errors.Unwrap(err) != ErrChain {
			t.Errorf("unexpected report for %s", tc.want)
		}
	}
	if ScanFailureCode(ErrStorage) != "storage" || ScanFailureCode(ErrIncident) != "incident" ||
		ScanFailureCode(ErrChain) != "verification" || ScanFailureCode(errors.New("untrusted")) != "unknown" {
		t.Fatal("non-source failure mislabeled")
	}
}

// Exercise the loop and reporting callback. The double supplies a cursor
// or a failed bootstrap and counts invalidation attempts. It cannot commit.
type scanCursor struct {
	driver.Conn
	driver.Connector
	invalidations int
	bootstrap     bool
	historyErr    error
	rollbacks     int
}

func (c *scanCursor) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *scanCursor) Close() error                                 { return nil }
func (c *scanCursor) Begin() (driver.Tx, error)                    { return c, nil }
func (*scanCursor) Commit() error                                  { panic("unexpected commit") }
func (c *scanCursor) Rollback() error                              { c.rollbacks++; return nil }
func (c *scanCursor) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.HasPrefix(query, "SELECT NOT EXISTS") {
		if c.historyErr != nil {
			return nil, c.historyErr
		}
		return &cursorRow{history: true}, nil
	}
	return &cursorRow{read: c.bootstrap}, nil
}
func (c *scanCursor) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if !strings.HasPrefix(query, "UPDATE huetix_utxo.cursor SET checked_at=NULL") {
		return nil, errors.New("unexpected statement")
	}
	c.invalidations++
	return driver.RowsAffected(1), nil
}

type cursorRow struct{ read, history bool }

func (r *cursorRow) Columns() []string {
	if r.history {
		return []string{"fresh"}
	}
	return []string{"height", "hash", "incident"}
}
func (*cursorRow) Close() error { return nil }
func (r *cursorRow) Next(v []driver.Value) error {
	if r.read {
		return io.EOF
	}
	r.read = true
	if r.history {
		v[0] = false
		return nil
	}
	v[0], v[1], v[2] = int64(100), strings.Repeat("a", 64), false
	return nil
}

type scanReader struct {
	network string
	fail    string
}

func (s scanReader) Position(context.Context) (btcsource.Position, error) {
	if s.fail == "position" {
		return btcsource.Position{}, btcsource.ErrChainChanged
	}
	return btcsource.Position{Network: s.network, TipHeight: 101, HeaderHeight: 101, TipHash: strings.Repeat("b", 64)}, nil
}
func (s scanReader) HashAt(_ context.Context, h uint64) (string, error) {
	if h == 101 {
		return "", ltcsource.ErrPublicBusy
	}
	if s.fail == "checkpoint" {
		return "", btcsource.ErrPublicRateLimit
	}
	return strings.Repeat("a", 64), nil
}
func (s scanReader) ReadBlock(context.Context, uint64) (btcsource.Block, error) {
	if s.fail == "block" {
		return btcsource.Block{}, fmt.Errorf("private.example: %w", ltcsource.ErrInvalid)
	}
	return btcsource.Block{Network: s.network, Height: 101, Hash: strings.Repeat("b", 64), ParentHash: strings.Repeat("a", 64), Time: uint64(time.Now().Unix())}, nil
}

func TestScanFailureBootstrapReadAndExistingHistory(t *testing.T) {
	for _, tc := range []struct {
		cause error
		want  string
	}{{context.DeadlineExceeded, "bootstrap_storage"}, {nil, "incident"}} {
		t.Run(tc.want, func(t *testing.T) {
			c := &scanCursor{bootstrap: true, historyErr: tc.cause}
			db := sql.OpenDB(c)
			defer db.Close()
			rail := &Rail{network: "bitcoin:main", db: db, source: scanReader{"bitcoin:main", "bootstrap"}}
			if more, err := rail.Step(t.Context()); more || err != ErrIncident {
				t.Fatal("bootstrap failure must still refuse initialization")
			}
			more, err := rail.step(t.Context())
			if more || !errors.Is(err, ErrIncident) || ScanFailureCode(err) != tc.want || c.rollbacks != 2 || c.invalidations != 0 {
				t.Fatalf("unexpected bootstrap report %q, rollbacks %d", ScanFailureCode(err), c.rollbacks)
			}
		})
	}
}

func TestScanFailureReportingKeepsStepAndInvalidates(t *testing.T) {
	for _, tc := range []struct{ network, stage, want string }{
		{"bitcoin:main", "position", "position_chain_disagreement"},
		{"bitcoin:main", "checkpoint", "checkpoint_http_429"},
		{"litecoin:main", "block", "block_invalid_response"},
		{"litecoin:main", "recheck", "recheck_http_503"},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			c := &scanCursor{}
			db := sql.OpenDB(c)
			defer db.Close()
			rail := &Rail{network: tc.network, db: db, source: scanReader{tc.network, tc.stage}}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			if more, err := rail.Step(ctx); more || err != ErrChain || c.invalidations != 1 {
				t.Fatal("Step no longer fails closed with the original sentinel")
			}
			var got string
			rail.Run(ctx, func(err error) {
				got = ScanFailureCode(err)
				cancel()
			})
			if got != tc.want || c.invalidations != 2 {
				t.Fatalf("got %q, invalidations %d", got, c.invalidations)
			}
		})
	}
}
