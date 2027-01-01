package ethnative

import (
	"context"
	"encoding/json"
	"testing"
)

func TestWorkspaceReplacementNeedsFullBlockAndReceipt(t *testing.T) {
	for _, blocked := range []string{"", "eth_getBlockByNumber", "eth_getTransactionReceipt"} {
		f := newFixture(t, 1)
		id := f.add(3, walletA, 2)
		f.override = func(method string, p []json.RawMessage, rid int) (string, bool) {
			if method == blocked {
				return string(wire(rid, nil)), true
			}
			return "", false
		}
		h, err := f.c.Header(context.Background(), 4)
		if err != nil || h != header(4) {
			t.Fatal("header must be readable")
		}
		err = f.c.CheckRead(context.Background(), h)
		if (err == nil) != (blocked == "") {
			t.Fatalf("blocked %q: %v", blocked, err)
		}
		if blocked == "" && (f.full[4] != 1 || f.full[3] != 1 || f.receipts[id] != 1) {
			t.Fatal("expected one block and one receipt")
		}
	}
}
