package gateway

import (
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
)

func TestBNBGrossProofLeaseDoesNotWaitWhileSQLMayBeLocked(t *testing.T) {
	var w BNBObservationWorker
	w.grossMu.Lock() // A competing observer revoking its proof.
	defer w.grossMu.Unlock()
	got := make(chan bool, 1)
	go func() {
		valid, release := w.holdGrossProof(bnbstore.GrossIssueKey{})
		got <- valid != nil || release != nil
	}()
	select {
	case claimed := <-got:
		if claimed {
			t.Fatal("acquired a proof while the observer was revoking")
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("issuance waited on the observer mutex while SQL locks may be held")
	}
}
