package tonsource

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/xssnick/tonutils-go/tvm/cell"
)

func TestUSDTSameBlockSelfReceipt(t *testing.T) {
	j := setupJetton(t)
	j.deployed = true
	ctx := context.Background()
	boundary, err := j.cfg.Boundary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := j.cfg.ResolveUSDTWallet(ctx, j.owner, boundary)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := j.cfg.VerifyUSDTWallet(ctx, binding, boundary)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		edit func(receipt, previous map[string]any)
	}{
		{name: "official self transfer"},
		{"different block", func(_, previous map[string]any) { previous["block_ref"].(map[string]any)["seqno"] = 1099 }},
		{"different predecessor", func(receipt, _ map[string]any) { receipt["prev_trans_hash"] = hashString(67) }},
		{"mismatched state", func(receipt, _ map[string]any) {
			receipt["account_state_before"].(map[string]any)["hash"] = hashString(46)
		}},
		{"omitted intermediate code", func(receipt, _ map[string]any) { delete(receipt["account_state_before"].(map[string]any), "code_hash") }},
		{"mismatched prior code", func(_, previous map[string]any) {
			previous["account_state_before"].(map[string]any)["code_hash"] = hashString(35)
		}},
		{"other outbound hash", func(_, previous map[string]any) {
			previous["out_msgs"].([]any)[0].(map[string]any)["hash"] = hashString(99)
		}},
		{"multiple prior outbound", func(_, previous map[string]any) {
			previous["out_msgs"] = append(previous["out_msgs"].([]any), map[string]any{"hash": hashString(99)})
		}},
		{"different originating owner", func(_, previous map[string]any) { previous["in_msg"].(map[string]any)["source"] = j.wallet.Raw() }},
		{"different receiving sender", func(receipt, _ map[string]any) { receipt["in_msg"].(map[string]any)["source"] = j.owner.Raw() }},
		{"other prior opcode", func(_, previous map[string]any) { withBody(previous, cell.BeginCell().MustStoreUInt(0, 32).EndCell()) }},
		{"prior special action", func(_, previous map[string]any) { bridgeAction(previous)["spec_actions"] = 1 }},
		{"missing prior special count", func(_, previous map[string]any) { delete(bridgeAction(previous), "spec_actions") }},
		{"prior activated", func(_, previous map[string]any) {
			previous["description"].(map[string]any)["compute_ph"].(map[string]any)["account_activated"] = true
		}},
		{"receiving action unclear", func(receipt, _ map[string]any) { bridgeAction(receipt)["spec_actions"] = 2 }},
		{"receiving skipped action", func(receipt, _ map[string]any) { bridgeAction(receipt)["skipped_actions"] = 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receipt, previous := jettonBridgeRows(j)
			if tc.edit != nil {
				tc.edit(receipt, previous)
			}
			candidate := decodeBridgeFixture(t, j.wallet, receipt)
			predecessor := decodeBridgeFixture(t, j.wallet, previous)
			if _, err := DecodeUSDT(candidate, proof); !errors.Is(err, ErrUSDTBeforeCode) {
				t.Fatalf("expected the exact before-code error, got %v", err)
			}
			obs, err := DecodeUSDTSelfReceipt(candidate, predecessor, proof)
			if tc.edit != nil {
				if !errors.Is(err, ErrUSDTBeforeCode) || obs.Eligible() {
					t.Fatalf("unproven receipt accepted: %v", err)
				}
				return
			}
			if err != nil || !obs.Eligible() || obs.SenderOwner != j.owner.Raw() ||
				obs.RawAmount != "9876543" || obs.ForwardTONRaw != "1" || string(obs.Memo) != testMemo {
				t.Fatalf("proven receipt rejected: %v, %s", err, obs.Review)
			}
			if !bytes.Equal(candidate.Raw, obs.Transaction.Raw) || obs.Transaction.BeforeCodeHash != ([32]byte{}) {
				t.Fatal("recovered observation replaced original evidence")
			}
		})
	}
}

func jettonBridgeRows(j *jettonFixture) (receipt, previous map[string]any) {
	receiving := cell.BeginCell().MustStoreUInt(usdtInternalTransfer, 32).MustStoreUInt(190, 64).
		MustStoreBigCoins(t3Amount(9_876_543)).MustStoreAddr(addrTL(j.owner)).
		MustStoreAddr(addrTL(j.owner)).MustStoreBigCoins(t3Amount(1)).MustStoreBoolBit(true).
		MustStoreRef(validBOC(testMemo, true)).EndCell()
	sending := cell.BeginCell().MustStoreUInt(jettonTransfer, 32).MustStoreUInt(190, 64).
		MustStoreBigCoins(t3Amount(9_876_543)).MustStoreAddr(addrTL(j.owner)).
		MustStoreAddr(addrTL(j.owner)).MustStoreBoolBit(false).MustStoreBigCoins(t3Amount(1)).
		MustStoreBoolBit(true).MustStoreRef(validBOC(testMemo, true)).EndCell()
	receipt = jettonRow(j.wallet, j.code, receiving, false)
	previous = jettonRow(j.wallet, j.code, sending, false)
	previous["lt"], previous["hash"] = receipt["prev_trans_lt"], receipt["prev_trans_hash"]
	previous["prev_trans_lt"], previous["prev_trans_hash"] = "9007199254741090", hashString(8)
	for _, row := range []map[string]any{receipt, previous} {
		row["orig_status"] = "active"
		compute := row["description"].(map[string]any)["compute_ph"].(map[string]any)
		compute["msg_state_used"], compute["account_activated"] = false, false
		action := bridgeAction(row)
		action["status_change"], action["skipped_actions"] = "unchanged", 0
	}
	receipt["account_state_before"] = map[string]any{"hash": hashString(19), "code_hash": nil}
	previous["account_state_after"] = map[string]any{"hash": hashString(19), "code_hash": nil}
	previous["account_state_before"] = map[string]any{"code_hash": base64.StdEncoding.EncodeToString(j.code.Hash())}
	incoming := receipt["in_msg"].(map[string]any)
	incoming["source"] = j.wallet.Raw()
	previous["in_msg"].(map[string]any)["source"] = j.owner.Raw()
	previous["out_msgs"] = []any{map[string]any{"hash": incoming["hash"]}}
	receipt["out_msgs"] = []any{map[string]any{"hash": hashString(72)}, map[string]any{"hash": hashString(73)}}
	bridgeAction(previous)["tot_actions"], bridgeAction(previous)["spec_actions"], bridgeAction(previous)["msgs_created"] = 1, 0, 1
	bridgeAction(receipt)["tot_actions"], bridgeAction(receipt)["spec_actions"], bridgeAction(receipt)["msgs_created"] = 3, 1, 2
	return receipt, previous
}
