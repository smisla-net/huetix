package tonsource

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"time"
)

// NativeReceiptWitness is opaque source custody, not proof of chain inclusion,
// stock release, or enrollment. No caller can mint it from Raw or transactions.
type NativeReceiptWitness struct {
	row nativePageRowWitness
	pin Boundary
}

// NativeReceiptEvidence is output-only metadata. It is never accepted instead
// of an opaque witness by the advisory producer.
type NativeReceiptEvidence struct {
	Receiver                        Address
	Receiving                       Cursor
	ReceivedAt, PinAt               time.Time
	MC, PinMC                       uint32
	Inbound, Body, Code, Root, File [32]byte
	Amount, Credit                  string
}

// PageWithNativeReceipt is a separate opt-in alternative for a caller already
// making this Page. It adds no requests and never changes the returned Page or
// its errors. Only one new head on a complete page to the exact nonempty
// saved stop is offered. The caller still owns the stock stop recheck/commit.
func (c *Client) PageWithNativeReceipt(ctx context.Context, account Address, b Boundary, next, stop Cursor) (Page, NativeReceiptWitness, error) {
	page, w, err := c.pageWithNativeRowWitness(ctx, account, b, next, stop, next)
	if err != nil || len(page.Transactions) != 1 || len(w.wire) == 0 || b.FileHash == [32]byte{} {
		return page, NativeReceiptWitness{}, err
	}
	return page, NativeReceiptWitness{w, b}, nil
}

func (w NativeReceiptWitness) MatchesReceiver(raw string) bool {
	return w.row.stamp.issuer != nil && w.row.stamp.receiver.Raw() == raw
}

// CanonicalMaterial revalidates the sealed original response and returns only
// a separate typed copy for the existing canonical fingerprint builder.
// Mutating the copy cannot affect or become another witness; Raw is excluded.
func (w NativeReceiptWitness) CanonicalMaterial() (Transaction, NativeReceiptEvidence, bool) {
	var absent Transaction
	var none NativeReceiptEvidence
	s := w.row.stamp
	if s.issuer == nil || !uniqueReceiptJSON(w.row.wire) {
		return absent, none, false
	}
	f, ok := s.issuer.classifyWitnessedNativeEmptyMemo(s.receiver, w.pin, s.stop, s.receiving, w.row)
	if !ok {
		return absent, none, false
	}
	row, err := decodeTransaction(json.RawMessage(w.row.wire), s.receiver, w.pin)
	if err != nil {
		return absent, none, false
	}
	row.Raw = nil
	return row, NativeReceiptEvidence{Receiver: f.receiver, Receiving: f.receiving, ReceivedAt: time.Unix(int64(f.receivedUnix), 0).UTC(),
		PinAt: w.pin.Time, MC: f.receiptMC, PinMC: f.pinMC, Inbound: f.inboundHash, Body: f.bodyRoot, Code: f.directCodeHash,
		Root: f.pinRoot, File: w.pin.FileHash, Amount: f.inboundRaw, Credit: f.creditRaw}, true
}

// Optional proof rejects ambiguous keys without tightening ordinary traversal.
func uniqueReceiptJSON(raw string) bool {
	if len(raw) == 0 || len(raw) > maxNativeReceiptWire {
		return false
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	var one func(int) bool
	one = func(depth int) bool {
		if depth > 32 {
			return false
		}
		t, e := d.Token()
		if e != nil {
			return false
		}
		switch t {
		case json.Delim('{'):
			seen := map[string]bool{}
			for d.More() {
				key, e := d.Token()
				s, ok := key.(string)
				if e != nil || !ok {
					return false
				}
				// On ASCII keys ToLower and encoding/json agree on case
				// equivalence. Refuse Unicode keys (including JSON escapes)
				// rather than attempting a second Unicode folding policy.
				for i := range len(s) {
					if s[i] >= 0x80 {
						return false
					}
				}
				folded := strings.ToLower(s)
				if seen[folded] {
					return false
				}
				seen[folded] = true
				if !one(depth + 1) {
					return false
				}
			}
			end, e := d.Token()
			return e == nil && end == json.Delim('}')
		case json.Delim('['):
			for d.More() {
				if !one(depth + 1) {
					return false
				}
			}
			end, e := d.Token()
			return e == nil && end == json.Delim(']')
		default:
			_, bad := t.(json.Delim)
			return !bad
		}
	}
	if !one(0) {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}
