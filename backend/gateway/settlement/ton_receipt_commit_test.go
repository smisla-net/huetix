package settlement

import (
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/tonsource"
)

func TestTONReceiptCommitMatchesOnlyAnExactKey(t *testing.T) {
	c := tonsource.Cursor{LT: 42, Hash: [32]byte{1}}
	s := TONReceiptCommit{receiver: "fixture-a", cursor: c}
	if !s.Matches("ton-mainnet", "fixture-a", c) {
		t.Fatal("the exact key must match")
	}
	differentLT := tonsource.Cursor{LT: c.LT + 1, Hash: c.Hash}
	differentHash := tonsource.Cursor{LT: c.LT, Hash: [32]byte{2}}
	if s.Matches("not-ton-mainnet", "fixture-a", c) || s.Matches("ton-mainnet", "fixture-b", c) ||
		s.Matches("ton-mainnet", "fixture-a", differentLT) || s.Matches("ton-mainnet", "fixture-a", differentHash) ||
		(TONReceiptCommit{}).ForReceiver("fixture-a") || (TONReceiptCommit{receiver: "fixture-a", cursor: tonsource.Cursor{LT: 42}}).ForReceiver("fixture-a") {
		t.Fatal("invalid, zero or differently scoped key matched")
	}
}
