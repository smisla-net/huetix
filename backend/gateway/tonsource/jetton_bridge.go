package tonsource

const jettonTransfer uint64 = 0x0f8a7ea5

// DecodeUSDTSelfReceipt recovers an explicitly null intermediate before-code
// when the same finalized Tether wallet sent and received the linked message
// within one block. The preceding transfer proves code continuity because it
// performed no special actions. The existing decoder decides eligibility.
func DecodeUSDTSelfReceipt(receipt, previous Transaction, proof JettonWalletProof) (USDTObservation, error) {
	var empty USDTObservation
	var zero [32]byte
	code := proof.WalletCodeHash
	if !receipt.finalized || !previous.finalized || receipt.Profile != ProfileFinalized || previous.Profile != receipt.Profile ||
		!proof.issued || proof.seal != proof.facts() || !proof.Deployed || proof.Binding.Master != usdtMasterAddress() ||
		receipt.Account != proof.Binding.Wallet || proof.Binding.Profile != receipt.Profile ||
		proof.MCSeqno < receipt.MCSeqno || proof.Last.LT < receipt.Cursor.LT ||
		previous.Account != receipt.Account || receipt.Prev.Empty() || receipt.Prev != previous.Cursor ||
		previous.Cursor.LT >= receipt.Cursor.LT || previous.Block != receipt.Block || previous.MCSeqno != receipt.MCSeqno ||
		previous.UnixTime != receipt.UnixTime || receipt.BeforeCodeHash != zero || previous.AfterCodeHash != zero ||
		code == zero || previous.BeforeCodeHash != code || receipt.AfterCodeHash != code {
		return empty, ErrUSDTBeforeCode
	}

	incoming, outgoing := receipt.Inbound, previous.Inbound
	if incoming == nil || incoming.Hash == zero || incoming.BodyHash == zero || incoming.Destination != receipt.Account ||
		incoming.Source != receipt.Account.Raw() || !is(incoming.Bounced, false) ||
		outgoing == nil || outgoing.BodyHash == zero || outgoing.Destination != receipt.Account || outgoing.Source != proof.Binding.Owner.Raw() ||
		!is(outgoing.Bounced, false) || !hasJettonTransferBody(outgoing) {
		return empty, ErrUSDTBeforeCode
	}

	var receiveWire, sendWire stateBridgeWire
	// The observed Tether receipt creates a notification and excess message,
	// and reserves balance. Only the preceding send must have no special action.
	if !activeBridgeTransition(receipt, 2, 1, &receiveWire) || !activeBridgeTransition(previous, 1, 0, &sendWire) ||
		receiveWire.Before == nil || sendWire.After == nil ||
		!null(receiveWire.Before.CodeHash) || !null(sendWire.After.CodeHash) {
		return empty, ErrUSDTBeforeCode
	}
	receiveState, receiveErr := ParseHash(receiveWire.Before.Hash)
	sendState, sendErr := ParseHash(sendWire.After.Hash)
	message, messageErr := ParseHash(sendWire.Outbound[0].Hash)
	if receiveErr != nil || sendErr != nil || messageErr != nil || receiveState == zero || receiveState != sendState ||
		message != incoming.Hash {
		return empty, ErrUSDTBeforeCode
	}

	decodeCopy := receipt
	decodeCopy.BeforeCodeHash = code
	observation, err := DecodeUSDT(decodeCopy, proof)
	if err != nil {
		return empty, err
	}
	if observation.Eligible() && (observation.SenderOwner != proof.Binding.Owner.Raw() ||
		observation.ResponseAddress == "" || observation.ForwardTONRaw == "0") {
		return empty, ErrUSDTBeforeCode
	}
	observation.Transaction = receipt
	return observation, nil
}

func hasJettonTransferBody(message *Message) bool {
	root, _, reason, err := verifiedBody(message)
	if err != nil || reason != "" || root == nil {
		return false
	}
	body, err := root.BeginParse()
	if err != nil || body.IsSpecial() {
		return false
	}
	opcode, err := body.LoadUInt(32)
	return err == nil && opcode == jettonTransfer
}
