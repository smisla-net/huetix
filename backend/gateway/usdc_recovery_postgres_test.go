package gateway

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

type usdcRecoveryPairFixture struct {
	profile                              USDCRuntimeConfig
	interrupt                            atomic.Pointer[func()]
	primary429                           atomic.Int32
	restored                             atomic.Bool
	failed, reserveA, receipts, primaryB atomic.Int32
}

func newUSDCRecoveryPairFixture(t *testing.T, world *usdcRuntimeWorld, profile USDCRuntimeConfig) *usdcRecoveryPairFixture {
	t.Helper()
	p := &usdcRecoveryPairFixture{profile: profile}
	dir := t.TempDir()
	file := func(host string, primary bool) string {
		s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			body, err := io.ReadAll(io.LimitReader(req.Body, 16384))
			var q struct {
				Method string
				Params []json.RawMessage
			}
			if err != nil || json.Unmarshal(body, &q) != nil {
				w.WriteHeader(400)
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			switch q.Method {
			case "eth_getLogs":
				var span struct{ Address, FromBlock, ToBlock string }
				if len(q.Params) != 1 || json.Unmarshal(q.Params[0], &span) != nil || span.Address != scanner.USDC {
					t.Error("incorrect USDC request")
					w.WriteHeader(400)
					return
				}
				switch {
				case primary && !p.restored.Load() && span.FromBlock == "0x66" && span.ToBlock == "0x66":
					p.failed.Add(1)
					w.WriteHeader(http.StatusForbidden)
					return
				case !primary && span.FromBlock == "0x66" && span.ToBlock == "0x66":
					p.reserveA.Add(1)
				case primary && p.restored.Load() && span.FromBlock == "0x67" && span.ToBlock == "0x67":
					// A valid empty B-only range creates a real split, not a cursor edit.
				case primary && p.restored.Load() && span.FromBlock == "0x68" && span.ToBlock == "0x68":
					p.primaryB.Add(1)
				default:
					t.Error("resumed from a non-saved checkpoint")
					w.WriteHeader(400)
					return
				}
			case "eth_getTransactionReceipt":
				if primary && !p.restored.Load() {
					p.primary429.Add(1)
					w.Header().Set("Retry-After", "3600")
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				if !primary {
					p.receipts.Add(1)
					if fn := p.interrupt.Swap(nil); fn != nil {
						(*fn)()
					}
				}
			}
			world.serve(w, req)
		}))
		s.Listener.Close()
		listener, err := net.Listen("tcp4", host+":0")
		if err != nil {
			t.Fatal(err)
		}
		s.Listener = listener
		s.Start()
		t.Cleanup(s.Close)
		name := filepath.Join(dir, host)
		if err = os.WriteFile(name, []byte(s.URL), 0600); err != nil {
			t.Fatal(err)
		}
		return name
	}
	p.profile.SourceFile = file("127.0.0.1", true)
	p.profile.Recovery = USDCRecoveryProfile{ReserveFile: file("127.0.0.2", false), PrimaryHistory: "10m", ReserveHistory: "30m"}
	return p
}

func (p *usdcRecoveryPairFixture) verifyFailure(t *testing.T, ctx context.Context, w *Workers, refs [2]string) {
	t.Helper()
	if w.usdc.observation.recovery == nil || w.usdc.quote != nil {
		t.Fatal("restore-only profile not mounted")
	}
	if advanced, err := w.usdc.observation.Step(ctx); advanced || !errors.Is(err, scanner.ErrUnavailable) ||
		p.failed.Load() != 1 || p.reserveA.Load() != 0 {
		t.Fatal("403 did not terminate the pinned primary pass", advanced, err)
	}
	var unchanged bool
	err := w.db.QueryRowContext(ctx, `SELECT
	  (SELECT count(*)=2 AND bool_and(height=101 AND block_hash=$3 AND checked AND NOT incident) FROM huetix_m0.usdc_scan_cursors)
	  AND NOT EXISTS (SELECT FROM huetix_m0.usdc_inbox)
	  AND NOT EXISTS (SELECT FROM huetix_m0.payment_effects WHERE trade_id IN ($1,$2))
	  AND NOT EXISTS (SELECT FROM huetix_m0.callback_outbox WHERE trade_id IN ($1,$2))`,
		refs[0], refs[1], fmt.Sprintf("0x%064x", 1101)).Scan(&unchanged)
	if err != nil || !unchanged {
		t.Fatal("403 changed a checkpoint or a payment", err)
	}
}

func (p *usdcRecoveryPairFixture) verifyReserve(t *testing.T, ctx context.Context, db *sql.DB, w *Workers) {
	t.Helper()
	var ok bool
	err := db.QueryRowContext(ctx, `SELECT count(*)=2 AND bool_and(height=102 AND block_hash=$1 AND checked AND NOT incident)
		FROM huetix_m0.usdc_scan_cursors`, fmt.Sprintf("0x%064x", 1102)).Scan(&ok)
	if err != nil || !ok || p.reserveA.Load() != 1 || p.receipts.Load() != 3 ||
		w.usdc.observation.recovery.Status().ActiveSource != scanner.SourceReserve {
		t.Fatal("reserve failed to commit both saved cursors with one receipt", err)
	}
}

// Stage one real range first. A fresh consumer has no warm evidence.
// The first cold read gets a one-hour 429; then the reserve returns
// a correct receipt AFTER its generation has already been invalidated.
func (p *usdcRecoveryPairFixture) verifyCold(t *testing.T, ctx context.Context, w *Workers, refs [2]string) {
	t.Helper()
	if ok, err := w.usdc.observation.Step(ctx); err != nil || !ok {
		t.Fatal("reserve stage", err)
	}
	keys, err := w.usdc.pending(ctx, "")
	if err != nil || len(keys) != 1 {
		t.Fatal("unexpected pending cohort", err)
	}
	key := keys[0].key
	w.usdc.fence.Forget(key) // evict only process-local evidence
	fresh, err := NewWorkers(w.db, "")
	if err != nil || fresh.ConfigureUSDC(p.profile) != nil {
		t.Fatal("cold restart", err)
	}
	r := fresh.usdc
	route := r.observation.recovery
	defer route.Close()
	defer r.source.Close()
	if moved, err := r.observation.Step(ctx); err != nil || moved || route.Status().ActiveSource != scanner.SourcePrimary {
		t.Fatal("cold anchor", err)
	}
	consumer := usdcstore.Consumer{DB: w.db, Fence: r.fence}
	refused := func() {
		t.Helper()
		if _, until, err := r.settleBatch(ctx, consumer, "", 1); err != nil || !until.IsZero() {
			t.Fatal("inherited primary cooldown", err)
		}
		if _, err := consumer.Process(ctx, key); !errors.Is(err, usdcstore.ErrSettlementUnverified) {
			t.Fatal("stale permit reusable", err)
		}
		var untouched bool
		err := w.db.QueryRowContext(ctx, `SELECT
		 (SELECT count(*)=2 AND bool_and(status='waiting') FROM huetix_m0.orders WHERE trade_id IN ($1,$2))
		 AND NOT EXISTS(SELECT FROM huetix_m0.payment_effects WHERE trade_id IN ($1,$2))
		 AND NOT EXISTS(SELECT FROM huetix_m0.callback_outbox WHERE trade_id IN ($1,$2))`, refs[0], refs[1]).Scan(&untouched)
		if err != nil || !untouched {
			t.Fatal("denied cold generation affected money", err)
		}
	}
	refused()
	if moved, err := r.observation.Step(ctx); err != nil || moved || p.primary429.Load() != 1 || route.Status().ActiveSource != scanner.SourceReserve {
		t.Fatal("one-hour primary cooldown blocked reserve", err)
	}
	source, old := route.ColdSource()
	interrupt := func() {
		// Simulate a concurrent, pinned scan losing its lane before
		// the delayed receipt returns. Neither peer can serve this pass.
		route.RejectCold(old, scanner.ErrUnavailable)
		if moved, err := r.observation.Step(ctx); moved || !errors.Is(err, scanner.ErrUnavailable) {
			t.Error("stale generation not revoked", err)
		}
	}
	p.interrupt.Store(&interrupt)
	refused()
	if route.Status().Generation == old || p.interrupt.Load() != nil {
		t.Fatal("did not encounter an in-flight generation change")
	}
	if unpin, ok := route.TryPinCold(source, old); ok {
		unpin()
		t.Fatal("stale generation pinned")
	}
	// The original independent process still needs a NEW complete
	// receipt after eviction. Its temporary permit must not survive.
	consumer = usdcstore.Consumer{DB: w.db, Fence: w.usdc.fence}
	if _, _, err := w.usdc.settleBatch(ctx, consumer, "", 1); err != nil {
		t.Fatal("cold reserve commit", err)
	}
	if left, err := w.usdc.pending(ctx, ""); err != nil || len(left) != 0 {
		t.Fatal("reserve did not finish A", err)
	}
	evidence, err := (usdcstore.Store{DB: w.db}).ReadPendingEvidence(ctx, key)
	if err != nil || w.usdc.fence.Allowed(key, evidence.Event.Recipient, evidence.Anchor) {
		t.Fatal("cold permit survived release", err)
	}
}

// Produce the split entirely through a verified, empty, B-only 103 scan.
// At 104 the two one-second fixture windows cover B but no longer A.
func (p *usdcRecoveryPairFixture) split(t *testing.T, ctx context.Context, db *sql.DB, world *usdcRuntimeWorld, addr []string, paidAt uint64) *Workers {
	t.Helper()
	world.setTimed(103, "", "", paidAt+2)
	cfg := p.profile
	cfg.Recovery.PrimaryHistory, cfg.Recovery.ReserveHistory = "1s", "1s"
	next, err := NewWorkers(db, "")
	if err != nil || next.ConfigureUSDC(cfg) != nil {
		t.Fatal("split observer", err)
	}
	w := next.usdc.observation
	cp, err := w.store.Snapshot(ctx)
	if err != nil || len(cp) != 2 || cp[0].Recipient != addr[0] || cp[1].Recipient != addr[1] || cp[0].Height != 102 || cp[1].Height != 102 {
		t.Fatal("expected two saved 102s", err)
	}
	var end scanner.Header
	scan := scanner.Scanner{TokenScope: scanner.USDCOnly, MaxBlocks: 1, GroupSize: 1, Source: w.source, Store: usdcObservationRange{Store: w.store, checkpoint: cp[1:], end: &end, applyGate: w.applyGate}}
	if moved, err := scan.Step(ctx); !moved || err != nil || end.Height != 103 {
		t.Fatal("create real split", err)
	}
	world.setTimed(104, addr[1], "12500000000000000000", paidAt+3)
	if moved, err := w.Step(ctx); !moved || err != nil {
		t.Fatal("held A starved reachable B", err)
	}
	for i, recipient := range addr {
		var height, stamp uint64
		var hash string
		var checked bool
		err := db.QueryRowContext(ctx, `SELECT height,block_time,block_hash,checked FROM huetix_m0.usdc_scan_cursors WHERE recipient=$1 AND NOT incident`, recipient).Scan(&height, &stamp, &hash, &checked)
		if err != nil || !checked || height != []uint64{102, 104}[i] || hash != fmt.Sprintf("0x%064x", height+1000) ||
			w.recoveryFor(recipient, height, hash, stamp, checked) != []string{"history_unavailable", "primary_checked"}[i] {
			t.Fatal("wrong split cursor or cross-project status", i, err)
		}
	}
	p.profile = cfg
	return next
}
