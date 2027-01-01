package ethnative

import (
	"encoding/json"

	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

// delegatedCandidate rebuilds evidence from the complete transaction. In
// particular a 21,000-gas plain-lane rejection cannot be promoted to an
// admitted smart-wallet payment without validating each signed field.
func (t transaction) delegatedCandidate(h ethsource.Header, expectedRecipient string, idx int64) (Event, bool, error) {
	want, ok := ordinaryAddress(expectedRecipient)
	if !ok || want != expectedRecipient || h.Height <= 0 || h.Time <= 0 || idx < 0 {
		return Event{}, false, ethsource.ErrInvalid
	}
	id, err := t.identity(h, idx)
	if err != nil {
		return Event{}, false, err
	}
	if t.To == nil {
		return Event{}, false, evidence("missing delegated transaction recipient")
	}
	var addr string
	if err := json.Unmarshal(t.To, &addr); err != nil {
		return Event{}, false, evidence("malformed delegated transaction recipient")
	}
	if addr == "" {
		// JSON null is a contract creation, not a direct receiving transaction.
		if string(t.To) == "null" {
			return Event{}, false, nil
		}
		return Event{}, false, evidence("empty delegated transaction recipient")
	}
	normalized, ok := hexFixed(addr, 20)
	if !ok {
		return Event{}, false, evidence("invalid delegated transaction recipient")
	}
	if normalized != want {
		return Event{}, false, nil
	}
	return t.directCandidate(h, id, normalized, idx, true)
}
