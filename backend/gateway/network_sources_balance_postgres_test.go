package gateway

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/networksettings"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

type workspaceBalanceSource struct {
	mountedTRONSource
	read func(context.Context, string) (string, string, error)
}

func (s *workspaceBalanceSource) AccountBalance(ctx context.Context, recipient string) (string, string, error) {
	return s.read(ctx, recipient)
}

func TestTRONWorkspaceBalanceReadsActiveGenerationAndDurableGatePG(t *testing.T) {
	migrate, db := prepareWorkspaceIssuanceDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	chain := &workspaceChain{name: networksettings.TRON}
	m := &workspaceSources{chains: map[string]*workspaceChain{networksettings.TRON: chain}}
	const recipient = "synthetic-recipient"
	reads := 0
	gen := func(revision int64, raw string) *chainGeneration {
		src := &workspaceBalanceSource{read: func(_ context.Context, got string) (string, string, error) {
			reads++
			if got != recipient {
				t.Fatal("wrong recipient")
			}
			return raw, "", nil
		}}
		return &chainGeneration{version: revision, close: func() {}, w: &Workers{
			tron: &tronRuntime{db: db, src: src},
		}}
	}
	old := gen(1, "1")
	chain.active.Store(old)
	cfg := &owner.Config{
		Ethereum: &owner.EthereumProjectConfig{},
		TRON:     &owner.TRONProjectConfig{},
	}
	m.bindOwner(cfg)
	read := func(want string, count int) {
		t.Helper()
		trx, usdt, err := cfg.Sources.TRONBalance(ctx, recipient)
		if trx != want || usdt != "" || reads != count ||
			(want == "" && !errors.Is(err, networksettings.ErrUnavailable)) || (want != "" && err != nil) {
			t.Fatalf("balance = %q/%q, %v, provider reads = %d", trx, usdt, err, reads)
		}
	}
	read("1", 1)
	if _, err := migrate.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_health
		SET retry_at=clock_timestamp()+interval '1 hour',last_error='provider_backoff' WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	read("", 1)
	if _, err := migrate.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_health
		SET retry_at='-infinity',last_error='' WHERE singleton`); err != nil {
		t.Fatal(err)
	}
	old.paused.Store(true)
	read("", 1)
	current := gen(2, "2")
	chain.active.Store(current)
	read("2", 2)

	started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	current.w.tron.src.(*workspaceBalanceSource).read = func(ctx context.Context, _ string) (string, string, error) {
		close(started)
		<-ctx.Done()
		close(canceled)
		<-release // model an independently bounded durable 429 write
		return "", "", ctx.Err()
	}
	stop := current.start(ctx)
	request := make(chan error, 1)
	go func() {
		_, _, err := cfg.Sources.TRONBalance(ctx, recipient)
		request <- err
	}()
	waitFor := func(done <-chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("timed out waiting for generation transition")
		}
	}
	func() {
		defer close(release)
		waitFor(started)
		stopped := make(chan struct{})
		go func() { stop(); close(stopped) }()
		waitFor(canceled)
		select {
		case <-stopped:
			t.Fatal("generation stopped before its account read released the quota write")
		default:
		}
		read("", 2)
	}()
	select {
	case err := <-request:
		if !errors.Is(err, networksettings.ErrUnavailable) {
			t.Fatalf("outgoing generation returned %v", err)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for account request to complete")
	}

	chain.active.Store(gen(3, "3"))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	read("", 2)
}
