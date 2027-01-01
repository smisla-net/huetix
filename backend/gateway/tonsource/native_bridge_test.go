package tonsource

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

func TestNativeSameBlockBeforeCodeRecovery(t *testing.T) {
	a := fixtureAddress(t)
	for _, tc := range []struct {
		name   string
		adjust func(receipt, previous map[string]any)
	}{
		{name: "finalized same-block self-transfer"},
		{"different shard block", func(_, previous map[string]any) { previous["block_ref"].(map[string]any)["seqno"] = 1099 }},
		{"wrong exact predecessor", func(receipt, _ map[string]any) { receipt["prev_trans_hash"] = hashString(7) }},
		{"different intermediate state", func(receipt, _ map[string]any) {
			receipt["account_state_before"].(map[string]any)["hash"] = hashString(20)
		}},
		{"zero intermediate state", func(receipt, previous map[string]any) {
			receipt["account_state_before"].(map[string]any)["hash"] = hashString(0)
			previous["account_state_after"].(map[string]any)["hash"] = hashString(0)
		}},
		{"unexpected explicit zero before code", func(receipt, _ map[string]any) {
			receipt["account_state_before"].(map[string]any)["code_hash"] = hashString(0)
		}},
		{"unsupported outer code", func(receipt, previous map[string]any) {
			receipt["account_state_after"].(map[string]any)["code_hash"] = hashString(70)
			previous["account_state_before"].(map[string]any)["code_hash"] = hashString(70)
		}},
		{"changed outer code", func(receipt, _ map[string]any) {
			receipt["account_state_after"].(map[string]any)["code_hash"] = hashString(70)
		}},
		{"different outgoing message", func(_, previous map[string]any) {
			previous["out_msgs"].([]any)[0].(map[string]any)["hash"] = hashString(99)
		}},
		{"unknown special-action count", func(_, previous map[string]any) { delete(bridgeAction(previous), "spec_actions") }},
		{"code or other special action", func(_, previous map[string]any) { bridgeAction(previous)["spec_actions"] = 1 }},
		{"skipped action", func(_, previous map[string]any) { bridgeAction(previous)["skipped_actions"] = 1 }},
		{"non-unchanged action status", func(receipt, _ map[string]any) { bridgeAction(receipt)["status_change"] = "deleted" }},
		{"compute uses state init", func(_, previous map[string]any) {
			previous["description"].(map[string]any)["compute_ph"].(map[string]any)["msg_state_used"] = true
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receipt, previous := bridgeRows(a)
			if tc.adjust != nil {
				tc.adjust(receipt, previous)
			}
			pay := decodeBridgeFixture(t, a, receipt)
			prev := decodeBridgeFixture(t, a, previous)
			if _, err := DecodeNative(pay, a, pay.SupportsNativeWallet()); !errors.Is(err, ErrNativeBeforeCode) {
				t.Fatalf("ordinary decoder must hold missing code evidence: %v", err)
			}
			recovered, err := RecoverNativeBeforeCode(pay, prev)
			if tc.adjust != nil {
				if !errors.Is(err, ErrNativeBeforeCode) {
					t.Fatalf("unsafe recovery returned %v", err)
				}
				return
			}
			if err != nil || !bytes.Equal(recovered.Raw, pay.Raw) || pay.BeforeCodeHash != ([32]byte{}) ||
				recovered.BeforeCodeHash != prev.BeforeCodeHash {
				t.Fatalf("recovery failed or changed original evidence: %v", err)
			}
			obs, err := DecodeNative(recovered, a, recovered.SupportsNativeWallet())
			if err != nil || !obs.Eligible() || obs.Mode != NativeActive || string(obs.Memo) != testMemo || obs.RawAmount != "1000000000" {
				t.Fatalf("unchanged native decoder rejected recovered evidence: %v (%s)", err, obs.Review)
			}
		})
	}
}

func bridgeRows(a Address) (receipt, previous map[string]any) {
	receipt = rowFor(a, headLT, 10, headLT-1, 9, true)
	previous = rowFor(a, headLT-1, 9, headLT-2, 8, true)
	for _, row := range []map[string]any{receipt, previous} {
		phase := row["description"].(map[string]any)["compute_ph"].(map[string]any)
		phase["msg_state_used"], phase["account_activated"], phase["exit_code"] = false, false, 0
		action := bridgeAction(row)
		action["status_change"], action["spec_actions"], action["skipped_actions"] = "unchanged", 0, 0
		action["tot_actions"], action["msgs_created"] = 0, 0
	}
	receipt["account_state_before"] = map[string]any{"hash": hashString(19), "code_hash": nil}
	previous["account_state_after"] = map[string]any{"hash": hashString(19), "code_hash": nil}
	in := receipt["in_msg"].(map[string]any)
	in["source"] = a.Raw()
	previous["out_msgs"] = []any{map[string]any{"hash": in["hash"]}}
	bridgeAction(previous)["tot_actions"], bridgeAction(previous)["msgs_created"] = 1, 1
	return receipt, previous
}

func bridgeAction(row map[string]any) map[string]any {
	return row["description"].(map[string]any)["action"].(map[string]any)
}

func decodeBridgeFixture(t *testing.T, a Address, row map[string]any) Transaction {
	t.Helper()
	wire, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := decodeTransaction(wire, a, fallbackBound())
	if err != nil {
		t.Fatal(err)
	}
	return tx
}
