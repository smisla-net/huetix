package gateway

import (
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
)

func TestUSDCIssueProofRejectsPreviousGenerationAtSameAnchor(t *testing.T) {
	w := &USDCObservationWorker{readyMaxLag: 8}
	addr := "0x" + strings.Repeat("a", 40)
	anchor := scanner.Header{Height: 100, Hash: "0x" + strings.Repeat("1", 64), Time: uint64(time.Now().Unix())}
	cohort := []scanner.Cursor{{Recipient: addr}}
	w.updateReadyView(anchor, cohort, anchor)
	before, generation, ok := w.readIssueProof(addr)
	if !ok || before.checkpoint != anchor {
		t.Fatalf("fresh original anchor not admitted: %+v %t", before, ok)
	}

	w.clearReadyView()
	if _, _, ok := w.readIssueProof(addr); ok {
		t.Fatal("cleared view remains ready")
	}
	w.updateReadyView(anchor, cohort, anchor)
	after, nextGeneration, ok := w.readIssueProof(addr)
	if !ok || after.checkpoint != before.checkpoint || nextGeneration != generation+1 {
		t.Fatalf("same anchor must requalify only in next generation: %+v generation %d -> %d, ready %t", after, generation, nextGeneration, ok)
	}
	if release := w.holdIssueProof(addr, generation, before.checkpoint); release != nil {
		release()
		t.Fatal("old generation crossed a clear/requalification")
	}
	release := w.holdIssueProof(addr, nextGeneration, after.checkpoint)
	if release == nil {
		t.Fatal("current generation denied")
	}
	release()
}

func TestUSDCIssueProofHealthyRefreshRequiresExactCheckpoint(t *testing.T) {
	w := &USDCObservationWorker{readyMaxLag: 8}
	addr := "0x" + strings.Repeat("a", 40)
	other := "0x" + strings.Repeat("b", 40)
	stamp := uint64(time.Now().Unix())
	old := scanner.Header{Height: 100, Hash: "0x" + strings.Repeat("1", 64), Time: stamp - 1}
	head := scanner.Header{Height: 101, Hash: "0x" + strings.Repeat("2", 64), Time: stamp}
	cohort := []scanner.Cursor{{Recipient: addr}}
	w.updateReadyView(old, cohort, old)
	_, generation, ok := w.readIssueProof(addr)
	if !ok {
		t.Fatal("original checkpoint not ready")
	}
	w.updateReadyView(head, cohort, head)
	now, refreshed, ok := w.readIssueProof(addr)
	if !ok || now.checkpoint != head || generation != refreshed {
		t.Fatalf("ordinary refresh invalidated generation or missed new anchor: %+v generation %d -> %d, ready %t", now, generation, refreshed, ok)
	}
	wrongHeight, wrongHash, wrongTime := head, head, head
	wrongHeight.Height--
	wrongHash.Hash = old.Hash
	wrongTime.Time--
	for name, checkpoint := range map[string]scanner.Header{
		"old": old, "height": wrongHeight, "hash": wrongHash, "time": wrongTime,
	} {
		t.Run(name, func(t *testing.T) {
			if release := w.holdIssueProof(addr, generation, checkpoint); release != nil {
				release()
				t.Fatal("different durable checkpoint admitted")
			}
		})
	}
	if release := w.holdIssueProof(other, generation, head); release != nil {
		release()
		t.Fatal("proof transferred across addresses")
	}
	release := w.holdIssueProof(addr, generation, head)
	if release == nil {
		t.Fatal("new exact checkpoint denied in same generation")
	}
	release()
}

func TestUSDCIssueProofRejectsExpiredViewAndAddress(t *testing.T) {
	addr := "0x" + strings.Repeat("a", 40)
	for _, test := range []struct {
		name                       string
		viewAge, proofAge, headAge time.Duration
	}{
		{name: "view TTL", viewAge: 2 * usdcReadyProofTTL},
		{name: "address TTL", proofAge: 2 * usdcReadyProofTTL},
		{name: "head clock freshness", headAge: 2 * time.Minute},
	} {
		t.Run(test.name, func(t *testing.T) {
			now := time.Now()
			header := scanner.Header{Height: 100, Hash: "0x" + strings.Repeat("1", 64), Time: uint64(now.Add(-test.headAge).Unix())}
			w := &USDCObservationWorker{readyMaxLag: 8}
			w.updateReadyView(header, []scanner.Cursor{{Recipient: addr}}, header)
			// Model old timestamps directly, without sleeping or racing a clock.
			w.readyView.at = now.Add(-test.viewAge)
			w.readyView.proof[addr] = usdcReadyProof{checkpoint: header, at: now.Add(-test.proofAge)}
			if _, _, ok := w.readIssueProof(addr); ok {
				t.Fatal("expired proof still reported ready")
			}
			if release := w.holdIssueProof(addr, w.readyView.generation, header); release != nil {
				release()
				t.Fatal("expired checkpoint admitted")
			}
		})
	}
}
