package gateway

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

func TestUSDCFairRotationBoundedEligibilityAndFallback(t *testing.T) {
	ctx := t.Context()
	oldest := []scanner.Cursor{{Recipient: "oldest", Height: 10}}
	head := scanner.Header{Height: 12}
	r := &usdcFairRotation{}
	calls := 0
	b := scanner.Cursor{Recipient: "other", Height: 11}
	pick := func(query context.Context, position string, h scanner.Header, scope []scanner.Cursor) (scanner.Cursor, string, error) {
		t.Helper()
		at, ok := query.Deadline()
		if !ok || time.Until(at) > usdcFairReadTimeout || h != head || !reflect.DeepEqual(scope, oldest) {
			t.Fatal("unbounded or mismatched optional selector inputs")
		}
		calls++
		switch calls {
		case 1:
			if position != "" {
				t.Fatal("unexpected initial rotation key")
			}
			return scanner.Cursor{}, "examined", nil
		case 2:
			if position != "examined" {
				t.Fatal("an empty page did not advance its examined key")
			}
			return scanner.Cursor{}, "not-committed", errors.New("optional selector unavailable")
		case 3:
			if position != "examined" {
				t.Fatal("a failed optional lookup moved its key")
			}
			return b, b.Recipient, nil
		case 4:
			if position != b.Recipient {
				t.Fatal("an attempted selection did not advance the key")
			}
			return scanner.Cursor{}, position, usdcstore.ErrSettlementUnverified
		}
		t.Fatal("unexpected extra optional lookup")
		return scanner.Cursor{}, "", nil
	}
	assertOldest := func(got []scanner.Cursor, err error) {
		t.Helper()
		if err != nil || !reflect.DeepEqual(got, oldest) {
			t.Fatal("the ordinary oldest pass was not kept")
		}
	}
	var off *usdcFairRotation
	assertOldest(off.choose(ctx, head, oldest, pick))
	for i := 1; i <= 16; i++ {
		// No watch/no advance are not eligible; a rejected source
		// boundary never invokes choose in the worker in the first place.
		if _, err := r.choose(ctx, head, nil, pick); err != nil {
			t.Fatal(err)
		}
		assertOldest(r.choose(ctx, scanner.Header{Height: 10}, oldest, pick))
		got, err := r.choose(ctx, head, oldest, pick)
		switch i {
		case 12:
			if err != nil || !reflect.DeepEqual(got, []scanner.Cursor{b}) {
				t.Fatal("one exact alternate was not selected on opportunity 12")
			}
		case 16:
			if !errors.Is(err, usdcstore.ErrSettlementUnverified) || got != nil {
				t.Fatal("a saturated conflict fence was masked as an optional failure")
			}
		default:
			assertOldest(got, err)
		}
		if calls != i/4 {
			t.Fatal("optional SELECT occurred outside the fourth eligible opportunity")
		}
	}
}

func TestUSDCFairRotationRejectsStaleOrDuplicateSelection(t *testing.T) {
	old := []scanner.Cursor{{Recipient: "old", Height: 9}}
	for _, candidate := range []scanner.Cursor{
		{Recipient: "behind-snapshot", Height: 8}, {Recipient: "at-head", Height: 11},
		{Recipient: "future", Height: 12}, {Recipient: "old", Height: 10},
	} {
		r := &usdcFairRotation{attempts: 3}
		choose := func(context.Context, string, scanner.Header, []scanner.Cursor) (scanner.Cursor, string, error) {
			return candidate, candidate.Recipient, nil
		}
		got, err := r.choose(t.Context(), scanner.Header{Height: 11}, old, choose)
		if err != nil || !reflect.DeepEqual(got, old) {
			t.Fatalf("fixed oldest interval was replaced by %q", candidate.Recipient)
		}
	}
}

func TestUSDCFairLookupTimeoutKeepsOldest(t *testing.T) {
	oldest := []scanner.Cursor{{Recipient: "old", Height: 1}}
	r := &usdcFairRotation{attempts: 3, position: "prior"}
	got, err := r.choose(t.Context(), scanner.Header{Height: 3}, oldest,
		func(query context.Context, _ string, _ scanner.Header, _ []scanner.Cursor) (scanner.Cursor, string, error) {
			<-query.Done()
			return scanner.Cursor{Recipient: "late", Height: 2}, "late", query.Err()
		})
	if err != nil || !reflect.DeepEqual(got, oldest) || r.position != "prior" || r.attempts != 0 {
		t.Fatal("a timed-out optional read added work, moved position or repeated the fair slot")
	}
}
