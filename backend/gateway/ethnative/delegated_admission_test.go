package ethnative

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

func TestDelegatedDirectAdmissionDoesNotPromotePlainRejection(t *testing.T) {
	const from = "0x16b9a82891338f9ba80e2d6970fdda79d1eb0dae"
	const to = "0x8894e0a0c962cb723c1976a4421c95949be2d4e3"
	const other = "0xa180fe01b906a1be37be6c534a3300785b20d947"
	header := ethsource.Header{Height: 100, Time: 1796540000, Hash: "0x" + strings.Repeat("b", 64)}
	raw := func(v string) json.RawMessage { return json.RawMessage(v) }
	base := transaction{
		Hash: "0x" + strings.Repeat("a", 64), BlockHash: header.Hash, BlockNumber: "0x64",
		TransactionIndex: "0x3", To: raw(`"` + to + `"`), From: from, Value: "0x5dc", Input: "0x", Type: "0x2", Gas: "0x5dc0", ChainID: raw(`"0x1"`), V: raw(`"0x0"`), YParity: raw(`"0x0"`), AccessList: raw("[]"),
	}
	for _, tc := range []struct {
		name   string
		change func(*transaction)
		want   bool
		reason string
		err    error
	}{
		{"bounded EIP1559", func(*transaction) {}, true, "", nil},
		{"signed legacy", func(t *transaction) {
			t.Type = "0x0"
			t.AccessList = nil
			t.V = raw(`"0x25"`)
			t.YParity = nil
			t.ChainID = nil
		}, true, "", nil},
		{"22k wrong chain", func(t *transaction) { t.ChainID = raw(`"0x38"`) }, false, "", ethsource.ErrEvidence},
		{"22k type 4", func(t *transaction) { t.Type = "0x4" }, false, "unsupported_type", nil},
		{"22k authorization", func(t *transaction) { t.AuthorizationList = raw("[{}]") }, false, "nonempty_authorization_list", nil},
		{"22k access", func(t *transaction) { t.AccessList = raw("[{}]") }, false, "nonempty_access_list", nil},
		{"22k incompatible legacy parity", func(t *transaction) { t.Type = "0x0"; t.AccessList = nil; t.V = raw(`"0x26"`) }, false, "", ethsource.ErrEvidence},
		{"22k legacy missing signature", func(t *transaction) { t.Type = "0x0"; t.AccessList = nil; t.V = nil }, false, "missing_chain_binding", nil},
		{"22k EIP1559 missing parity", func(t *transaction) { t.V = nil; t.YParity = nil }, false, "missing_signature_parity", nil},
		{"wallet execution payload", func(t *transaction) { t.Input = "0x1122" }, false, "nonempty_input", nil},
		{"over bounded execution", func(t *transaction) { t.Gas = "0x100000" }, false, "delegated_gas_limit", nil},
		{"not addressed to project", func(t *transaction) { t.To = raw(`"` + other + `"`) }, false, "", nil},
		{"anchor mismatch", func(t *transaction) { t.BlockHash = "0x" + strings.Repeat("c", 64) }, false, "", ethsource.ErrEvidence},
		{"contract create", func(t *transaction) { t.To = raw("null") }, false, "", nil},
		{"self transfer", func(t *transaction) { t.From = to }, false, "self_transfer", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := base
			tc.change(&tx)
			ev, seen, err := tx.delegatedCandidate(header, to, 3)
			if !errors.Is(err, tc.err) || (seen && ev.Disposition == "") != tc.want || ev.Reason != tc.reason {
				t.Fatalf("delegated admission: seen=%t disposition=%q reason=%q err=%v", seen, ev.Disposition, ev.Reason, err)
			}
			if tc.want && (ev.Raw != "1500" || ev.To != to || ev.From != from || ev.BlockHash != header.Hash) {
				t.Fatal("exact direct evidence changed")
			}
		})
	}
	legacy, shown, err := base.candidate(header, base.Hash, to, 3)
	if err != nil || !shown || legacy.Disposition != Unsupported || legacy.Reason != "nonordinary_gas_limit" {
		t.Fatalf("ordinary lane changed: %+v, %t, %v", legacy, shown, err)
	}
}
