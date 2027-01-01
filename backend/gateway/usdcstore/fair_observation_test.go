package usdcstore

import (
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
)

func TestSelectFairObservationBoundedPageEligibility(t *testing.T) {
	watch := func(recipient string, height uint64, incident bool) fairWatch {
		return fairWatch{cursor: scanner.Cursor{Recipient: recipient, Height: height}, incident: incident}
	}
	// The order handed in by SQL can wrap once. An outsider at the same
	// height as the oldest cohort remains eligible if outside its cap.
	page := []fairWatch{
		watch("C", 10, false), watch("D", 14, false), watch("E", 15, false),
		watch("F", 11, true), watch("G", 11, false), watch("A", 9, false),
		watch("B", 10, false),
	}
	oldest := map[string]struct{}{"C": {}}
	blocked := func(recipient string) bool { return recipient == "G" }
	c, position := selectFairPage("B", 14, 10, oldest, page, blocked)
	if c != page[6].cursor || position != "B" {
		t.Fatal("eligibility ignored exact head, future, incident, fence or oldest snapshot")
	}
	c, position = selectFairPage("B", 14, 10, oldest, page[:6], blocked)
	if c.Recipient != "" || position != "A" {
		t.Fatal("a page with no candidate did not advance through all examined keys")
	}
	c, position = selectFairPage("A", 14, 10, oldest, nil, blocked)
	if c.Recipient != "" || position != "A" {
		t.Fatal("an empty slice fabricated a candidate or rotation position")
	}
}
