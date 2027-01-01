package tonsource

import "encoding/json"

// nativeEmptyMemoFacts are only source-local classifier facts. They are not
// chain attestation, project attribution, invoice metadata or an authorization
// to persist or expose a receipt. Nothing in the ordinary reader uses them.
type nativeEmptyMemoFacts struct {
	network, profile               string
	receiver                       Address
	receiving                      Cursor
	receivedUnix, receiptMC, pinMC uint32
	block                          BlockRef
	inboundHash, bodyRoot          [32]byte
	directCodeHash, pinRoot        [32]byte
	inboundRaw, creditRaw          string
}

// classifyNativeEmptyMemo intentionally is not exported. wire must be the
// exact row provided by the trusted source for this receiver under this pin.
// authorized checks the unchanged same-client boundary, not the origin of
// wire. Before future integration a private source-reader seam must bind the
// row and pin; never call this on arbitrary API input or saved provider JSON.
// No read, project scope, memo substitution, settlement decision or error
// from this optional classifier can enter the financial decoder.
func (c *Client) classifyNativeEmptyMemo(receiver Address, pin Boundary, wire json.RawMessage) (nativeEmptyMemoFacts, bool) {
	var none nativeEmptyMemoFacts
	if c == nil || !c.authorized(receiver, pin) || pin.Profile != ProfileFinalized || pin.RootHash == [32]byte{} {
		return none, false
	}
	tx, err := decodeTransaction(wire, receiver, pin)
	if err != nil || !tx.finalized || !tx.SupportsNativeWallet() {
		return none, false
	}
	m, d := tx.Inbound, tx.Description
	if m == nil || m.Source == "" || m.Destination != receiver || m.Bounce == nil || !is(m.Bounced, false) ||
		d.Type != "ord" || tx.Outgoing != 0 || !is(d.Aborted, false) || !is(d.Destroyed, false) ||
		(!missing(d.Bounce) && !null(d.Bounce)) || d.Credit == nil || d.Credit.Amount == nil ||
		d.Compute == nil || !is(d.Compute.Skipped, false) || !is(d.Compute.Success, true) ||
		d.Compute.ExitCode == nil || (*d.Compute.ExitCode != 0 && *d.Compute.ExitCode != 1) {
		return none, false
	}
	if a := d.Action; a != nil && (!is(a.Valid, true) || !is(a.Success, true) ||
		!is(a.NoFunds, false) || a.ResultCode == nil || *a.ResultCode != 0) {
		return none, false
	}
	inbound, inErr := rawUnits(m.Value)
	credit, creditErr := rawUnits(*d.Credit.Amount)
	if inErr != nil || creditErr != nil || inbound.Sign() <= 0 || credit.Sign() <= 0 {
		return none, false
	}

	root, cells, reason, err := verifiedBody(m)
	if err != nil || reason != "" || root == nil || cells != 1 {
		return none, false
	}
	bodyRoot := [32]byte(root.Hash())
	if bodyRoot == [32]byte{} || bodyRoot != m.BodyHash {
		return none, false
	}
	s, err := root.BeginParse()
	if err != nil || s.IsSpecial() || s.RefsNum() != 0 {
		return none, false
	}
	switch s.BitsLeft() {
	case 0: // Canonical empty ordinary cell.
	case 32: // Op0 with no bytes after it.
		op, e := s.LoadUInt(32)
		if e != nil || op != 0 {
			return none, false
		}
	default:
		return none, false
	}
	// No optional decoded representation is necessary to prove an empty
	// body. A contradictory asserted text may only narrow the subset.
	if !missing(m.decoded) && !null(m.decoded) {
		var hint struct{ Comment, Text *string }
		if json.Unmarshal(m.decoded, &hint) != nil ||
			hint.Comment != nil && *hint.Comment != "" || hint.Text != nil && *hint.Text != "" {
			return none, false
		}
	}
	return nativeEmptyMemoFacts{
		network: Network, profile: pin.Profile, receiver: receiver, receiving: tx.Cursor,
		receivedUnix: tx.UnixTime, receiptMC: tx.MCSeqno, pinMC: pin.MCSeqno, block: tx.Block,
		inboundHash: m.Hash, bodyRoot: bodyRoot, directCodeHash: tx.BeforeCodeHash, pinRoot: pin.RootHash,
		inboundRaw: inbound.String(), creditRaw: credit.String(),
	}, true
}
