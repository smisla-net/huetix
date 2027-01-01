package ethnative

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

func TestDelegatedFinalizedDiscoveryDoesNoReceiptOrTraceWork(t *testing.T) {
	f := newFixture(t, 2)
	id1 := f.add(3, walletA, 2)
	id2 := f.add(3, walletB, 1)
	bad := f.add(4, walletA, 4)
	_ = f.add(4, unrelated, 4)
	f.mutateTx(3, 0, func(tx map[string]any) { tx["gas"] = "0x5dc0" })
	d, err := f.c.DiscoverDelegated(context.Background(), header(4), header(2), 4, []string{walletA, walletB})
	if err != nil || d.End != header(4) || len(d.Candidates) != 2 || len(d.Unsupported) != 1 {
		t.Fatalf("unexpected coverage: %+v, %v", d, err)
	}
	for i, want := range []string{id1, id2} {
		ev := d.Candidates[i]
		if ev.TxHash != want || ev.Disposition != "" || ev.GasUsed != 0 || ev.TxIndex != int64(i) {
			t.Fatalf("unproved candidate lost identity or acquired settlement evidence: %+v", ev)
		}
	}
	if got := d.Unsupported[0]; got.TxHash != bad || got.Reason != "unsupported_type" {
		t.Fatalf("unsupported signed profile lost its disposition: %+v", got)
	}
	if len(f.receipts) != 0 || !reflect.DeepEqual(f.full, map[int]int{3: 1, 4: 1}) {
		t.Fatalf("delegated discovery unexpectedly fetched receipt/extra block: %v %v", f.receipts, f.full)
	}
	r, err := f.c.Scan(context.Background(), header(4), header(2), 4, []string{walletA, walletB})
	if err != nil || len(r.Events) != 3 || r.Events[0].Reason != "nonordinary_gas_limit" ||
		r.Events[1].Disposition != Verified || f.receipts[id2] != 1 {
		t.Fatalf("ordinary scanner behavior changed: %+v, %v", r, err)
	}
}

func TestDelegatedDiscoveryFailsClosedWithoutPartialCandidateList(t *testing.T) {
	for _, mode := range []string{"wrong batch", "wrong parent", "malformed relevant tx", "duplicate scope"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t, 2)
			f.add(3, walletA, 2)
			f.add(4, walletB, 1)
			scope := []string{walletA, walletB}
			switch mode {
			case "wrong parent":
				f.block[4]["parentHash"] = word(99)
			case "malformed relevant tx":
				f.mutateTx(4, 0, func(tx map[string]any) { tx["authorizationList"] = nil })
			case "wrong batch":
				f.block[4]["transactions"] = nil
			case "duplicate scope":
				scope = append(scope, walletB)
			}
			d, err := f.c.DiscoverDelegated(context.Background(), header(4), header(2), 4, scope)
			want := ethsource.ErrEvidence
			if mode == "duplicate scope" {
				want = ethsource.ErrInvalid
			}
			if !errors.Is(err, want) || d.End != (ethsource.Header{}) || len(d.Candidates) != 0 || len(f.receipts) != 0 {
				t.Fatalf("partial or mismatched delegated result: %+v %v", d, err)
			}
		})
	}
}
