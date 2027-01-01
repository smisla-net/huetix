package tonworker

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/tonsource"
)

func TestResumedTONBackfillDoesNotRenewReceivingProof(t *testing.T) {
	const acct = "0:0000000000000000000000000000000000000000000000000000000000000041"
	now := time.Now().UTC().Truncate(time.Second)
	pin := now.Add(-3 * time.Minute)
	digest := func(n byte) string {
		var hash [32]byte
		hash[31] = n
		return base64.StdEncoding.EncodeToString(hash[:])
	}
	calls := make(chan string, 32)
	// The same strict TON v3 wire and account/finality validation used by the
	// stock schedule fixture, with a no-inbound synthetic transaction.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var v any
		switch r.URL.Path {
		case "/api/v3/masterchainInfo":
			calls <- "boundary"
			v = map[string]any{"last": map[string]any{
				"global_id": -239, "gen_utime": strconv.FormatInt(now.Unix(), 10),
				"workchain": -1, "shard": "8000000000000000", "seqno": 120,
			}}
		case "/api/v3/transactions":
			q := r.URL.Query()
			if r.Method != http.MethodGet || q.Get("account") != acct || q.Get("sort") != "desc" {
				http.Error(w, "unexpected fixture scope", http.StatusBadRequest)
				return
			}
			if q.Get("end_lt") == "1" {
				calls <- "saved-page"
			} else if q.Get("end_lt") == "" && q.Get("limit") == "1" {
				calls <- "head"
			} else {
				http.Error(w, "unexpected fixture page", http.StatusBadRequest)
				return
			}
			v = map[string]any{"transactions": []any{map[string]any{
				"account": acct, "hash": digest(9), "lt": "1", "prev_trans_lt": "0", "prev_trans_hash": digest(0),
				"now": pin.Add(-time.Second).Unix(), "mc_block_seqno": 100, "emulated": false, "finality": "finalized",
				"block_ref":   map[string]any{"workchain": 0, "shard": "8000000000000000", "seqno": 1100},
				"orig_status": "uninit", "end_status": "uninit", "description": map[string]any{"type": "ord"},
				"in_msg": nil, "out_msgs": []any{},
			}}}
		default:
			http.Error(w, "unexpected fixture route", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(v)
	}))
	defer upstream.Close()
	src, err := tonsource.NewClient(tonsource.Config{Endpoint: upstream.URL + "/api/v3"})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	address, err := tonsource.ParseAddress(acct)
	if err != nil {
		t.Fatal(err)
	}
	b, err := src.Boundary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seed, ok, err := src.Head(ctx, address, b)
	if err != nil || !ok || !seed.SupportsOwnerAfterState() {
		t.Fatalf("invalid synthetic finalized test anchor: %t %v", ok, err)
	}
	cert, _, err := fingerprint(seed)
	if err != nil {
		t.Fatal(err)
	}
	assertCalls := func(want ...string) {
		t.Helper()
		var exact []string
		for len(calls) > 0 {
			exact = append(exact, <-calls)
		}
		if strings.Join(exact, ",") != strings.Join(want, ",") {
			t.Fatalf("wire calls %v; want %v", exact, want)
		}
	}
	assertCalls("boundary", "head")
	f := &resumeBackfillFixture{
		account: acct, profile: b.Profile, seed: seed.Cursor, cert: cert, pin: pin,
		running: true, pinMC: 101, watchMC: 90,
	}
	db := sql.OpenDB(f)
	defer db.Close()
	w, err := New(db, src)
	if err != nil || w.Ready(acct) {
		t.Fatalf("restart opened an unqualified watch: %v", err)
	}
	if moved, err := w.Step(ctx); err != nil || !moved {
		t.Fatalf("saved pin failed to complete: moved=%t %v", moved, err)
	}
	assertCalls("boundary", "saved-page")
	if f.running || f.last != seed.Cursor || f.watchMC != f.pinMC || f.inbox != 1 {
		t.Fatal("historical completion did not release the exact saved frontier once")
	}
	if w.Ready(acct) || f.ready || f.state != "verifying" {
		t.Fatalf("resumed old pin renewed receiving proof: local=%t db=%t state=%s", w.Ready(acct), f.ready, f.state)
	}
	if moved, err := w.Step(ctx); err != nil || moved || !w.Ready(acct) ||
		!f.ready || f.state != "ready" || f.last != seed.Cursor || f.inbox != 1 || f.watchMC != b.MCSeqno {
		t.Fatalf("ordinary fresh HEAD did not renew only readiness: moved=%t %v", moved, err)
	}
	assertCalls("boundary", "head")
}

// In-memory database/sql recorder for this one opt-in-free stock path. It
// records SQL values and preserves the persisted backfill between two Steps;
// PostgreSQL behavior and settlement are not claimed by this offline case.
type resumeBackfillFixture struct {
	account, profile, state string
	seed, last              tonsource.Cursor
	cert                    []byte
	pin                     time.Time
	pinMC, watchMC          uint32
	running, ready          bool
	inbox                   int
}

func (f *resumeBackfillFixture) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *resumeBackfillFixture) Driver() driver.Driver                        { return f }
func (f *resumeBackfillFixture) Open(string) (driver.Conn, error)             { return f, nil }
func (f *resumeBackfillFixture) Close() error                                 { return nil }
func (f *resumeBackfillFixture) Begin() (driver.Tx, error)                    { return f, nil }
func (f *resumeBackfillFixture) Commit() error                                { return nil }
func (f *resumeBackfillFixture) Rollback() error                              { return nil }
func (f *resumeBackfillFixture) Prepare(q string) (driver.Stmt, error) {
	return nil, fmt.Errorf("unexpected prepare: %s", q)
}

func (f *resumeBackfillFixture) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	var values []driver.Value
	switch {
	case strings.Contains(q, "FROM huetix_m0.ton_owners o"):
		values = []driver.Value{f.account, nativeRail, f.account, ""}
	case q == readWatch:
		values = []driver.Value{textLT(f.last), hashBytes(f.last), nil, int64(f.watchMC), f.profile,
			"", nil, nil, int64(0), time.Unix(0, 0), false, "", nil}
		if f.running {
			values[5], values[6], values[7] = textLT(f.seed), hashBytes(f.seed), f.cert
			values[8], values[9], values[10] = int64(f.pinMC), f.pin, true
			values[11], values[12] = textLT(f.seed), hashBytes(f.seed)
		} else if !f.last.Empty() {
			values[2] = f.cert
		}
	case strings.HasPrefix(q, "SELECT 1 FROM huetix_m0.ton_watch"):
		values = []driver.Value{int64(1)}
	default:
		return nil, fmt.Errorf("unexpected query: %s", q)
	}
	return &resumeBackfillRow{values: values}, nil
}

func (f *resumeBackfillFixture) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	switch {
	case q == "SAVEPOINT verified_page":
	case strings.HasPrefix(q, "INSERT INTO huetix_m0.ton_inbox"):
		f.inbox++
	case strings.HasPrefix(q, "UPDATE huetix_m0.ton_watch SET last_lt"):
		if args[0].Value != f.account || args[1].Value != textLT(f.seed) ||
			string(args[2].Value.([]byte)) != string(hashBytes(f.seed)) ||
			string(args[3].Value.([]byte)) != string(f.cert) || args[4].Value != int64(f.pinMC) {
			return nil, fmt.Errorf("historical frontier changed")
		}
		f.last, f.watchMC, f.ready = f.seed, f.pinMC, args[5].Value.(bool)
		if strings.Contains(q, "source_state=$7") && len(args) == 7 {
			f.state = args[6].Value.(string)
		} else if strings.Contains(q, "source_state=CASE WHEN $6::boolean") && len(args) == 6 {
			f.recordOrdinaryReady()
		} else {
			return nil, fmt.Errorf("unexpected completion readiness SQL")
		}
	case strings.HasPrefix(q, "DELETE FROM huetix_m0.ton_backfill"):
		f.running = false
	case strings.HasPrefix(q, "UPDATE huetix_m0.ton_watch SET mc_seqno="):
		f.watchMC, f.ready = uint32(args[4].Value.(int64)), args[5].Value.(bool)
		f.recordOrdinaryReady()
	default:
		return nil, fmt.Errorf("unexpected execution: %s", q)
	}
	return driver.RowsAffected(1), nil
}

func (f *resumeBackfillFixture) recordOrdinaryReady() {
	f.state = "unsupported_wallet"
	if f.ready {
		f.state = "ready"
	}
}

type resumeBackfillRow struct {
	values []driver.Value
	done   bool
}

func (r *resumeBackfillRow) Columns() []string { return make([]string, len(r.values)) }
func (r *resumeBackfillRow) Close() error      { return nil }
func (r *resumeBackfillRow) Next(dst []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	copy(dst, r.values)
	return nil
}
