package tonsource

import "encoding/json"

type stateBridgeWire struct {
	Before *struct {
		Hash     string
		CodeHash json.RawMessage `json:"code_hash"`
	} `json:"account_state_before"`
	After *struct {
		Hash     string
		CodeHash json.RawMessage `json:"code_hash"`
	} `json:"account_state_after"`
	Description struct {
		Compute *struct {
			UsedMessageState *bool `json:"msg_state_used"`
			Activated        *bool `json:"account_activated"`
		} `json:"compute_ph"`
		Action *struct {
			StatusChange string  `json:"status_change"`
			Total        *uint16 `json:"tot_actions"`
			Special      *uint16 `json:"spec_actions"`
			Skipped      *uint16 `json:"skipped_actions"`
			Created      *uint16 `json:"msgs_created"`
		} `json:"action"`
	}
	Outbound []struct{ Hash string } `json:"out_msgs"`
}

// RecoverNativeBeforeCode reconstructs the one missing intermediate code hash
// in a contiguous finalized, same-block self-transfer. Both transactions
// explicitly report successful ordinary execution without activation or code
// actions. Only a decode copy is enriched; callers keep the original wire and
// fingerprint for persistence and cursor checks.
func RecoverNativeBeforeCode(receipt, previous Transaction) (Transaction, error) {
	var zero [32]byte
	if !receipt.finalized || !previous.finalized || receipt.Profile != ProfileFinalized || previous.Profile != receipt.Profile ||
		!receipt.Account.valid || previous.Account != receipt.Account || receipt.Prev.Empty() || receipt.Prev != previous.Cursor ||
		previous.Cursor.LT >= receipt.Cursor.LT || previous.Block != receipt.Block || previous.MCSeqno != receipt.MCSeqno ||
		previous.UnixTime != receipt.UnixTime || receipt.BeforeCodeHash != zero || previous.AfterCodeHash != zero ||
		previous.BeforeCodeHash != receipt.AfterCodeHash || !standardWallets()[receipt.AfterCodeHash] {
		return Transaction{}, ErrNativeBeforeCode
	}
	in := receipt.Inbound
	if in == nil || in.Hash == zero || in.Destination != receipt.Account || in.Source != receipt.Account.Raw() {
		return Transaction{}, ErrNativeBeforeCode
	}
	var incoming, outgoing stateBridgeWire
	if !activeBridgeTransition(receipt, 0, 0, &incoming) || !activeBridgeTransition(previous, 1, 0, &outgoing) ||
		incoming.Before == nil || outgoing.After == nil || !null(incoming.Before.CodeHash) || !null(outgoing.After.CodeHash) {
		return Transaction{}, ErrNativeBeforeCode
	}
	inState, inErr := ParseHash(incoming.Before.Hash)
	outState, outErr := ParseHash(outgoing.After.Hash)
	message, messageErr := ParseHash(outgoing.Outbound[0].Hash)
	if inErr != nil || outErr != nil || messageErr != nil || inState == zero || inState != outState || message != in.Hash {
		return Transaction{}, ErrNativeBeforeCode
	}
	receipt.BeforeCodeHash = previous.BeforeCodeHash
	return receipt, nil
}

func activeBridgeTransition(t Transaction, sent, special uint16, wire *stateBridgeWire) bool {
	d := t.Description
	if t.OrigStatus != "active" || t.EndStatus != "active" || t.Outgoing != int(sent) ||
		d.Type != "ord" || !is(d.Aborted, false) || !is(d.Destroyed, false) || (!missing(d.Bounce) && !null(d.Bounce)) ||
		d.Compute == nil || !is(d.Compute.Skipped, false) || !is(d.Compute.Success, true) || d.Compute.ExitCode == nil || *d.Compute.ExitCode != 0 ||
		d.Action == nil || !is(d.Action.Valid, true) || !is(d.Action.Success, true) || !is(d.Action.NoFunds, false) ||
		d.Action.ResultCode == nil || *d.Action.ResultCode != 0 || json.Unmarshal(t.Raw, wire) != nil || len(wire.Outbound) != int(sent) {
		return false
	}
	compute, action := wire.Description.Compute, wire.Description.Action
	return compute != nil && is(compute.UsedMessageState, false) && is(compute.Activated, false) &&
		action != nil && action.StatusChange == "unchanged" &&
		action.Total != nil && *action.Total == sent+special && action.Created != nil && *action.Created == sent &&
		action.Special != nil && *action.Special == special && action.Skipped != nil && *action.Skipped == 0
}
