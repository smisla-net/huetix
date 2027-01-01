package bnbsource

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

type failingRecoveryRPC struct {
	*fixtureRPC
	fail string
}

func (r failingRecoveryRPC) Call(ctx context.Context, method string, params []any) (json.RawMessage, error) {
	if method == r.fail {
		return nil, ErrRateLimited
	}
	return r.fixtureRPC.Call(ctx, method, params)
}

func TestRecoveryBoundaryRechecksWholeBlockAfterReceipt429(t *testing.T) {
	ctx := context.Background()
	a := transaction(0, ordinaryFrom, watchedA, "0x10000000000000001", "0x")
	saved := Header{Height: 100, Timestamp: header101.Timestamp - 1, Hash: anchor100.Hash, ParentHash: digest(99)}
	main := newFixture(t, header101, a)
	primary := NewVerifier(failingRecoveryRPC{main, "eth_getTransactionReceipt"})
	b, err := primary.Bound(ctx)
	if err != nil {
		t.Fatal(err)
	}
	full, err := primary.ReadBlock(ctx, b, saved.Anchor(), []string{watchedA})
	expectNoBlock(t, full, err, ErrRateLimited)
	res := newFixture(t, header102, a)
	res.set(headerMap(saved, []string{}), "eth_getBlockByNumber", "0x64", false)
	res.set(headerMap(header101, []string{}), "eth_getBlockByNumber", "0x65", false)
	res.setReceipt(a, "0x1", "0x5208")
	res.eoa(watchedA)
	reserve := NewVerifier(res)
	accepted := b.Head()
	rb, err := reserve.RecoveryBoundary(ctx, ErrRateLimited, saved.Anchor(), saved.Timestamp, &accepted)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := reserve.ReadBlock(ctx, b, saved.Anchor(), []string{watchedA})
	expectNoBlock(t, foreign, err, ErrOutsideBoundary)
	block, err := reserve.ReadBlock(ctx, rb, saved.Anchor(), []string{watchedA})
	if err != nil || block.Header != header101 || len(block.Events) != 1 || block.Events[0].RawAmount != "18446744073709551617" {
		t.Fatalf("block=%+v error=%v", block, err)
	}
	if len(res.recorded()) != 10 {
		t.Fatalf("incomplete independent verification: %v", res.recorded())
	}
}

func TestRecoveryBoundaryRejectsUnavailabilityLookalikesAndDivergence(t *testing.T) {
	ctx := context.Background()
	saved := Header{Height: 100, Timestamp: header101.Timestamp - 1, Hash: anchor100.Hash, ParentHash: digest(99)}
	for _, tc := range []struct {
		name                  string
		cause                 error
		head                  Header
		savedHash, targetHash string
		want                  error
		noRPC                 bool
	}{
		{"evidence", ErrEvidence, header102, saved.Hash, header101.Hash, ErrUnavailable, true},
		{"joined evidence", errors.Join(ErrRateLimited, ErrEvidence), header102, saved.Hash, header101.Hash, ErrUnavailable, true},
		{"oversize", ErrLimit, header102, saved.Hash, header101.Hash, ErrUnavailable, true},
		{"lagging", ErrRateCooldown, saved, saved.Hash, header101.Hash, ErrOutsideBoundary, false},
		{"cursor fork", ErrUnavailable, header102, digest(666), header101.Hash, ErrEvidence, false},
		{"accepted target fork", ErrRateLimited, header102, saved.Hash, digest(999), ErrEvidence, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, tc.head)
			ss, aa := saved, header101
			ss.Hash, aa.Hash = tc.savedHash, tc.targetHash
			f.set(headerMap(ss, []string{}), "eth_getBlockByNumber", "0x64", false)
			f.set(headerMap(aa, []string{}), "eth_getBlockByNumber", "0x65", false)
			b, err := NewVerifier(f).RecoveryBoundary(ctx, tc.cause, saved.Anchor(), saved.Timestamp, &header101)
			if b.owner != nil || !errors.Is(err, tc.want) || (tc.noRPC && len(f.recorded()) != 0) {
				t.Fatalf("boundary=%+v err=%v want=%v calls=%v", b, err, tc.want, f.recorded())
			}
		})
	}
}
