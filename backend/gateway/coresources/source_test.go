package coresources

import (
	"context"
	"errors"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/btcsource"
	"github.com/smisla-net/huetix/backend/gateway/networksettings"
)

func TestManualCheckCannotReplaceScanWindow(t *testing.T) {
	for _, network := range []string{"bitcoin", "litecoin"} {
		t.Run(network, func(t *testing.T) {
			source := newSource(nil, network, nil)
			store := &Store{rails: map[string]*Source{network: source}}
			if !source.lock(t.Context()) {
				t.Fatal("scanner lock")
			}
			defer source.unlock()
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			var rev int64
			_, err := store.Check(ctx, network, Check{Revision: &rev, Target: "primary"})
			if !errors.Is(err, networksettings.ErrUnavailable) || len(source.probe) != 0 || len(source.gate) != 1 {
				t.Fatal("cancelled probe should leave the active scan untouched", err)
			}
		})
	}
}

func TestCoreSourceEndpointAndDistinctBackup(t *testing.T) {
	for _, raw := range []string{
		"http://node.gateway.org/", "https://127.0.0.1/rpc", "https://loop.local/rpc",
		"https://node.gateway.org:8332/", "https://node.gateway.org/?password=secret",
		"https://user:pass@node.gateway.org/", "https://node.gateway.org/#secret",
	} {
		if validEndpoint(&Endpoint{URL: raw}) {
			t.Fatal("refused RPC accepted")
		}
	}
	if !validEndpoint(&Endpoint{URL: "https://node.gateway.org/rpc", Username: "read-only", Password: "synthetic"}) {
		t.Fatal("public Core URL was rejected")
	}
	primary := &Endpoint{URL: "https://node.gateway.org/rpc"}
	for _, reserve := range []*Endpoint{nil, {URL: "https://NODE.gateway.org/other"}, {URL: "https://node.gateway.org:443/other"}} {
		if validConfiguration(configuration{Primary: primary, Reserve: reserve}, flags{Backup: true}) {
			t.Fatal("backup not independently addressed")
		}
	}
	if validConfiguration(configuration{Reserve: &Endpoint{URL: "https://other.gateway.org/rpc"}}, flags{Backup: true}) {
		t.Fatal("backup without primary")
	}
}

type fakeCore struct {
	position btcsource.Position
	hash     string
	block    btcsource.Block
	err      error
}

func (f *fakeCore) Position(context.Context) (btcsource.Position, error)       { return f.position, f.err }
func (f *fakeCore) HashAt(context.Context, uint64) (string, error)             { return f.hash, f.err }
func (f *fakeCore) ReadBlock(context.Context, uint64) (btcsource.Block, error) { return f.block, f.err }
func (*fakeCore) CloseIdleConnections()                                        {}

func TestCoreSourceCrossCheckRejectsDisagreement(t *testing.T) {
	const network = "litecoin:main"
	core := &fakeCore{position: btcsource.Position{Network: network, TipHeight: 100, HeaderHeight: 100, TipHash: "block"}, hash: "block",
		block: btcsource.Block{Network: network, Height: 100, Hash: "block"}}
	other := *core
	read := verifiedSource{network: network, provider: core, witness: &other}
	if _, err := read.Position(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := read.HashAt(t.Context(), 100); err != nil {
		t.Fatal(err)
	}
	if _, err := read.ReadBlock(t.Context(), 100); err != nil {
		t.Fatal(err)
	}
	other.hash = "disagree"
	if _, err := read.HashAt(t.Context(), 100); !errors.Is(err, btcsource.ErrChainChanged) {
		t.Fatal("unwitnessed checkpoint")
	}
	if _, err := read.ReadBlock(t.Context(), 100); !errors.Is(err, btcsource.ErrChainChanged) {
		t.Fatal("unwitnessed block")
	}
	other.position.TipHeight = 101
	if _, err := read.Position(t.Context()); !errors.Is(err, btcsource.ErrChainChanged) {
		t.Fatal("behind provider retained authority")
	}
	other.err = networksettings.ErrUnavailable
	if _, err := read.Position(t.Context()); err == nil {
		t.Fatal("missing witness retained authority")
	}
}

func TestCoreSourceEarlyPositionRetryRequiresPinnedPublicPair(t *testing.T) {
	for _, role := range []string{"public", "primary", "reserve"} {
		pinned := recordPosition{reading: &reading{role: role}}
		if pinned.ScanPublicPair() != (role == "public") {
			t.Errorf("unexpected public-pair eligibility for %s", role)
		}
	}
}
