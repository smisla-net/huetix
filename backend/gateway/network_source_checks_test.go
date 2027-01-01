package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
	"github.com/smisla-net/huetix/backend/gateway/networksettings"
	"github.com/smisla-net/huetix/backend/gateway/tron"
)

func TestProviderCheckSchedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p := newProviderCheck()
		var checks atomic.Int32
		go p.watch(ctx, func(context.Context) { checks.Add(1) })
		synctest.Wait()
		if checks.Load() != 1 {
			t.Fatal("no initial check")
		}
		time.Sleep(41 * time.Second)
		synctest.Wait()
		if checks.Load() != 2 {
			t.Fatal("no refresh before diagnostic expiry")
		}
		p.changed()
		synctest.Wait()
		if checks.Load() != 3 {
			t.Fatal("saving a source did not request a check")
		}
		cancel()
		synctest.Wait()
		time.Sleep(time.Minute)
		if checks.Load() != 3 {
			t.Fatal("checks continued after shutdown")
		}
	})
}

func TestTRONAlternateCredentialCooldown(t *testing.T) {
	p := newProviderCheck()
	const limited, other = "fixture-alternate-limited", "fixture-alternate-other"
	var checks int
	verify := func(_ context.Context, key string) error {
		checks++
		if key == limited && checks == 1 {
			return &tron.HTTPError{Status: http.StatusTooManyRequests, RetryAfter: 20 * time.Second}
		}
		return nil
	}
	start := time.Now()
	var denied *tron.HTTPError
	if err := p.checkTRONCandidate(t.Context(), limited, verify); !errors.As(err, &denied) {
		t.Fatal("expected synthetic rate limit", err)
	}
	key := sha256.Sum256([]byte(limited))
	if until := p.tronCandidateHolds[key]; until.Before(start.Add(20 * time.Second)) {
		t.Fatal("cooldown shorter than Retry-After", until)
	}
	if err := p.checkTRONCandidate(t.Context(), limited, verify); !errors.Is(err, networksettings.ErrUnavailable) || checks != 1 {
		t.Fatal("rate-limited key probed before Retry-After", err, checks)
	}
	if err := p.checkTRONCandidate(t.Context(), other, verify); err != nil || checks != 2 {
		t.Fatal("unrelated key was blocked", err, checks)
	}
	p.tronCandidateHolds[key] = start.Add(-time.Second)
	if err := p.checkTRONCandidate(t.Context(), limited, verify); err != nil || checks != 3 || len(p.tronCandidateHolds) != 0 {
		t.Fatal("expired cooldown did not allow recovery", err, checks)
	}
}

func TestProviderDiagnosticsPostgres(t *testing.T) {
	migrate, db := prepareWorkspaceIssuanceDB(t)
	ctx, key := t.Context(), make([]byte, 32)
	bsc, err := bscsettings.New(db, key)
	if err != nil {
		t.Fatal(err)
	}
	store, err := networksettings.New(db, key)
	if err != nil {
		t.Fatal(err)
	}
	m := &workspaceSources{db: db, store: store, bsc: &workspaceBSC{settings: bsc}, checks: map[string]*providerCheck{}}
	for _, name := range []string{"bsc", "ethereum", "tron", "ton"} {
		m.checks[name] = newProviderCheck()
	}
	const first, next = "https://rpc.example.com/main", "https://rpc.example.org/chain"
	dials := 0
	probe := func(_ context.Context, name, value string, rotate bool) error {
		dials++
		if name != "bsc" || rotate || value != first && value != next {
			t.Fatal("unconfigured network or wrong revision probed")
		}
		return nil
	}
	for name := range m.checks {
		if state, err := m.checkUsing(ctx, name, probe); err != nil || state != "missing" || dials != 0 {
			t.Fatal(name, state, err, dials)
		}
	}
	if err := bsc.Seed(ctx, first); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if state, err := m.checkUsing(ctx, "bsc", probe); err != nil || state != "ready" || dials != 1 {
			t.Fatal("health or short cache", state, err, dials)
		}
	}
	if state, err := m.alertState(ctx, "bsc"); err != nil || state != "ready" {
		t.Fatal("alerts did not share the diagnostic", state, err)
	}
	p := m.checks["bsc"]
	stale := *p.last.Load()
	stale.at = time.Now().Add(-2 * time.Minute)
	p.last.Store(&stale)
	if p.state(stale.revision, true).Status != "pending" {
		t.Fatal("stale success displayed")
	}
	replace := func(_ context.Context, _, value string, _ bool) error {
		if value != first {
			t.Fatal("wrong provider read")
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := bsc.SaveGlobal(ctx, tx, stale.revision, next); err != nil {
			t.Fatal(err)
		}
		return tx.Commit()
	}
	if _, err := m.checkUsing(ctx, "bsc", replace); !errors.Is(err, networksettings.ErrConflict) {
		t.Fatal("old results must not certify a new endpoint", err)
	}
	fail := func(context.Context, string, string, bool) error { return networksettings.ErrUnavailable }
	if state, err := m.checkUsing(ctx, "bsc", fail); err != nil || state != "unavailable" {
		t.Fatal("failed source reported as healthy", state, err)
	}
	failed := *p.last.Load()
	failed.at = time.Now().Add(-10 * time.Second)
	p.last.Store(&failed)
	if state, err := m.checkUsing(ctx, "bsc", probe); err != nil || state != "ready" || dials != 2 {
		t.Fatal("recovery", state, err, dials)
	}
	lock, err := migrate.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	block := func(ctx context.Context, _, _ string, _ bool) error {
		if _, err := lock.ExecContext(ctx, `LOCK TABLE huetix_coss.bsc IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		return nil
	}
	p.last.Store(nil)
	bounded, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	if _, err := m.checkUsing(bounded, "bsc", block); !errors.Is(err, networksettings.ErrUnavailable) || bounded.Err() != nil || p.last.Load() != nil {
		t.Fatal("stalled revision read retained the check gate or published a result", err)
	}
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	if state, err := m.checkUsing(ctx, "bsc", probe); err != nil || state != "ready" || dials != 3 {
		t.Fatal("recovery after SQL timeout", state, err, dials)
	}
}
