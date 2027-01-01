package ethsource

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"
)

// TestEthereumReserveKnownArchiveControl checks retained archive evidence offline.
// When the original provider cannot serve history, independently retained
// numbers, hashes and known receipt-local events are the inputs. A new provider
// agreeing on the saved anchor can still return a syntactically valid empty
// answer for a known positive window. That answer must not qualify the source.
func TestEthereumReserveKnownArchiveControl(t *testing.T) {
	const base int64 = 1_700_000_000
	saved := Header{Height: 1, Hash: hash(1), Time: base + 2}
	final := Header{Height: 3, Hash: hash(3), Time: base + 6}
	control := []Event{
		{TxHash: hash(99), BlockHash: hash(2), Contract: USDT, From: sender, To: a, Raw: "110000", Height: 2, Time: base + 4, TxIndex: 6, LogIndex: 9, Ordinal: 1},
		{TxHash: hash(99), BlockHash: hash(2), Contract: USDC, From: sender, To: b, Raw: "110000", Height: 2, Time: base + 4, TxIndex: 6, LogIndex: 10, Ordinal: 2},
	}
	for _, tc := range []struct {
		name     string
		anchorOK bool
		hasProof bool
		wantErr  error
		wantLogs int
		wantGets int
	}{
		{"matching_archive", true, true, nil, 1, 1},
		{"same_anchor_successful_empty_but_control_is_positive", true, false, nil, 1, 0},
		{"same_anchor_missing_archived_receipt", true, false, ErrEvidence, 1, 1},
		{"same_anchor_explicit_rate_limit", true, false, ErrRateLimit, 1, 0},
		{"different_hash_at_saved_position", false, false, nil, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reserve := initial(t)
			t.Cleanup(reserve.client.Close)
			reserve.base = base
			reserve.override = func(method string, params []json.RawMessage) (int, string, bool) {
				switch tc.name {
				case "same_anchor_successful_empty_but_control_is_positive":
					if method == "eth_getLogs" {
						return http.StatusOK, `{"jsonrpc":"2.0","id":1,"result":[]}`, true
					}
				case "same_anchor_missing_archived_receipt":
					if method == "eth_getTransactionReceipt" {
						return http.StatusOK, `{"jsonrpc":"2.0","id":1,"result":null}`, true
					}
				case "same_anchor_explicit_rate_limit":
					if method == "eth_getLogs" {
						return http.StatusTooManyRequests, "", true
					}
				case "different_hash_at_saved_position":
					if method == "eth_getBlockByNumber" && len(params) == 2 && string(params[0]) == `"0x1"` {
						return http.StatusOK, `{"jsonrpc":"2.0","id":1,"result":{"number":"0x1","hash":"` + hash(4) + `","timestamp":"` + tag(saved.Time) + `"}}`, true
					}
				}
				return 0, "", false
			}
			heads, err := reserve.client.Heads(t.Context())
			if err != nil || heads.Finalized != final {
				t.Fatal("candidate did not pin chain 1 and numbered finalized")
			}
			anchor, err := reserve.client.Header(t.Context(), saved.Height)
			if err != nil || (anchor == saved) != tc.anchorOK {
				t.Fatal("unexpected saved-position comparison")
			}

			// The fixture covers a known positive exactly as its stock parser
			// expects: inclusive window 1..3, two contracts, two recipient topics.
			// No request to the original provider and no fallback to latest.
			var proof []Event
			if anchor == saved {
				proof, err = reserve.client.Scan(t.Context(), final, 1, 3, reserve.scopes)
			}
			if !errors.Is(err, tc.wantErr) || slices.Equal(proof, control) != tc.hasProof ||
				reserve.counts["eth_getLogs"] != tc.wantLogs || reserve.counts["eth_getTransactionReceipt"] != tc.wantGets {
				t.Fatal("archive control classification changed")
			}
			if tc.wantErr == ErrRateLimit && RetryAfter(err) != 37*time.Second {
				t.Fatal("lost provider cooldown")
			}
		})
	}
}
