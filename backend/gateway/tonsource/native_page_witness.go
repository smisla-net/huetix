package tonsource

import (
	"context"
	"crypto/sha256"
	"encoding/json"
)

const maxNativeReceiptWire = 64 << 10

// nativePageRowWitness is an internal capture of exact response bytes, never a
// caller's Raw, prepared before the Page (with its mutable Raw slices) escapes.
// Its stamp records source-local custody, not cryptographic chain inclusion.
type nativePageRowWitness struct {
	wire  string
	stamp nativePageRowStamp
}

type nativePageRowStamp struct {
	issuer          *Client
	boundary        boundaryFacts
	receiver        Address
	receiving, stop Cursor
	digest          [32]byte
}

// pageWithNativeRowWitness is an unmounted alternative for a future caller
// already making this Page read. It does not add any request to Client.Page.
// Only the explicitly selected row on a complete page to a nonempty saved
// stop is captured. In particular it does not replace the worker's separate
// recheck of the saved stop evidence, successful durable release, or enrollment.
func (c *Client) pageWithNativeRowWitness(ctx context.Context, receiver Address, pin Boundary, next, stop, want Cursor) (Page, nativePageRowWitness, error) {
	var none nativePageRowWitness
	if c == nil {
		return Page{}, none, ErrConfig
	}
	page, err := c.Page(ctx, receiver, pin, next, stop)
	if err != nil {
		return page, none, err
	}
	if pin.Profile != ProfileFinalized || pin.RootHash == [32]byte{} ||
		!page.Reached || page.Next != stop || stop.Empty() || !want.valid() || want.Empty() {
		return page, none, nil
	}
	for _, row := range page.Transactions {
		if row.Account == receiver && row.Cursor == want {
			// Bound the optional work before creating a second copy or hash.
			// The ordinary authenticated decoder retains its own Raw and limit.
			if len(row.Raw) == 0 || len(row.Raw) > maxNativeReceiptWire {
				return page, none, nil
			}
			w := nativePageRowWitness{
				wire: string(row.Raw), // independent of every returned slice
				stamp: nativePageRowStamp{
					issuer: c, boundary: pin.facts(), receiver: receiver,
					receiving: want, stop: stop, digest: sha256.Sum256(row.Raw),
				},
			}
			return page, w, nil
		}
	}
	return page, none, nil
}

// classifyWitnessedNativeEmptyMemo requires exactly the page's selected
// receiving identity and pin, including client lineage. A missing/tampered
// witness is only the absence of optional facts, never a traversal error.
func (c *Client) classifyWitnessedNativeEmptyMemo(receiver Address, pin Boundary, stop, want Cursor, w nativePageRowWitness) (nativeEmptyMemoFacts, bool) {
	var none nativeEmptyMemoFacts
	s := w.stamp
	if c == nil || s.issuer != c || !c.authorized(receiver, pin) || s.boundary != pin.facts() ||
		s.receiver != receiver || s.stop != stop || s.receiving != want || w.wire == "" {
		return none, false
	}
	wire := json.RawMessage(w.wire)
	if sha256.Sum256(wire) != s.digest {
		return none, false
	}
	facts, ok := c.classifyNativeEmptyMemo(receiver, pin, wire)
	if !ok || facts.receiving != want {
		return none, false
	}
	return facts, true
}
