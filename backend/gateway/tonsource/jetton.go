package tonsource

import "fmt"

const usdtInternalTransfer uint64 = 0x178d4519

// ErrUSDTBeforeCode identifies a valid-shaped active receipt blocked by a
// missing before-code hash. It preserves the ordinary wire error category.
var ErrUSDTBeforeCode = fmt.Errorf("%w: USDT before-code evidence missing", ErrWire)

type USDTObservation struct {
	Transaction                  Transaction
	Binding                      JettonBinding
	RawAmount, ForwardTONRaw     string
	SenderOwner, ResponseAddress string
	QueryID                      uint64 // diagnostic only, never a source identity
	Memo                         []byte
	BodyRoot                     [32]byte
	Review                       string
}

func (o USDTObservation) Eligible() bool {
	return o.Review == "" && o.BodyRoot != [32]byte{} && o.RawAmount != "" && NativeInvoiceMemo(o.Memo)
}

// DecodeUSDT accounts only for the actual finalized receiving jetton wallet
// transaction. Gas, a sender transaction, notification and excesses are not
// token receipts. The authenticated pinned wallet program admits messages
// from the official master or the genuine sender wallet derivation.
func DecodeUSDT(tx Transaction, p JettonWalletProof) (USDTObservation, error) {
	o := USDTObservation{Transaction: tx, Binding: p.Binding}
	review := func(reason string) (USDTObservation, error) { o.Review = reason; return o, nil }
	if !tx.finalized {
		return o, ErrUnfinalized
	}
	if !p.issued || p.seal != p.facts() || p.Binding.Master != usdtMasterAddress() ||
		tx.Account != p.Binding.Wallet || tx.Profile != p.Binding.Profile {
		return o, ErrJettonBinding
	}
	if !p.Deployed || p.WalletCodeHash == [32]byte{} {
		return review("jetton_wallet_not_deployed")
	}
	if tx.Cursor.LT == p.Last.LT && tx.Cursor.Hash != p.Last.Hash {
		return o, ErrHistoryConflict
	}
	m := tx.Inbound
	if m == nil || m.Source == "" {
		return review("not_internal_payment")
	}
	if _, err := ParseAddress(m.Source); err != nil {
		return review("invalid_jetton_sender_wallet")
	}
	if m.Destination != p.Binding.Wallet {
		return review("wrong_jetton_recipient")
	}
	if m.Bounced == nil || m.Bounce == nil {
		return o, ErrWire
	}
	if *m.Bounced {
		return review("bounced")
	}
	root, count, reason, e := verifiedBody(m)
	if e != nil {
		return o, e
	}
	if reason == "missing_body" {
		return o, ErrWire
	}
	if root == nil {
		return review(reason)
	}
	s, e := root.BeginParse()
	if e != nil {
		return o, ErrWire
	}
	if s.IsSpecial() || s.BitsLeft() < 32 {
		return review("unsupported_jetton_opcode")
	}
	op, e := s.LoadUInt(32)
	if e != nil || op != usdtInternalTransfer {
		return review("unsupported_jetton_opcode")
	}
	if reason := checkJettonExecution(tx, p.WalletCodeHash); reason != "" {
		switch reason {
		case "incomplete_wire":
			return o, ErrWire
		case "missing_before_code":
			return o, ErrUSDTBeforeCode
		default:
			return review(reason)
		}
	}
	query, e := s.LoadUInt(64)
	if e != nil {
		return review("invalid_internal_transfer")
	}
	amount, e := s.LoadBigCoins()
	if e != nil || amount.Sign() <= 0 {
		return review("invalid_jetton_amount")
	}
	from, e := s.LoadAddr()
	if e != nil || from == nil {
		return review("invalid_jetton_sender")
	}
	if !from.IsAddrNone() {
		if !standardAddress(from, false) {
			return review("invalid_jetton_sender")
		}
		o.SenderOwner = senderRaw(from)
	} else if m.Source != p.Binding.Master.Raw() {
		return review("invalid_jetton_sender")
	}
	response, e := s.LoadAddr()
	if e != nil || response == nil {
		return review("invalid_jetton_response_address")
	}
	if !response.IsAddrNone() {
		if !standardAddress(response, true) {
			return review("invalid_jetton_response_address")
		}
		o.ResponseAddress = senderRaw(response)
	}
	forward, e := s.LoadBigCoins()
	if e != nil {
		return review("invalid_jetton_forward_amount")
	}
	byRef, e := s.LoadBoolBit()
	if e != nil {
		return review("invalid_jetton_forward_payload")
	}
	if byRef {
		if s.BitsLeft() != 0 || s.RefsNum() != 1 {
			return review("invalid_jetton_forward_payload")
		}
		s, e = s.LoadRef()
		if e != nil {
			return review("invalid_jetton_forward_payload")
		}
		count--
	}
	memo, reason, e := commentCell(s, count)
	if e != nil {
		return o, e
	}
	o.QueryID = query
	o.ForwardTONRaw = forward.String()
	o.RawAmount = amount.String()
	o.Memo = memo
	if reason != "" {
		return review(reason)
	}
	if !NativeInvoiceMemo(memo) {
		return review("not_invoice_memo")
	}
	o.BodyRoot = [32]byte(root.Hash())
	return o, nil
}

func checkJettonExecution(tx Transaction, code [32]byte) string {
	d := tx.Description
	if d.Type != "ord" {
		return "not_ordinary"
	}
	if !missing(d.Bounce) && !null(d.Bounce) {
		return "jetton_bounce_phase"
	}
	if d.Aborted == nil || d.Destroyed == nil || d.Compute == nil || d.Compute.Skipped == nil {
		return "incomplete_wire"
	}
	if *d.Aborted || *d.Destroyed || *d.Compute.Skipped {
		return "jetton_compute_failed"
	}
	if d.Compute.Success == nil || d.Compute.ExitCode == nil {
		return "incomplete_wire"
	}
	if !*d.Compute.Success || *d.Compute.ExitCode != 0 && *d.Compute.ExitCode != 1 {
		return "jetton_compute_failed"
	}
	if a := d.Action; a != nil {
		if a.Valid == nil || a.Success == nil || a.NoFunds == nil || a.ResultCode == nil {
			return "incomplete_wire"
		}
		if !*a.Valid || !*a.Success || *a.NoFunds || *a.ResultCode != 0 {
			return "jetton_action_failed"
		}
	}
	if tx.EndStatus != "active" {
		return "unsupported_jetton_wallet_state"
	}
	if tx.AfterCodeHash == [32]byte{} {
		return "incomplete_wire"
	}
	if tx.AfterCodeHash != code {
		return "jetton_code_mismatch"
	}
	switch tx.OrigStatus {
	case "active":
		if tx.BeforeCodeHash == [32]byte{} {
			return "missing_before_code"
		}
		if tx.BeforeCodeHash != code {
			return "jetton_code_mismatch"
		}
	case "uninit", "nonexist":
		if tx.BeforeCodeHash != [32]byte{} {
			return "jetton_code_mismatch"
		}
	default:
		return "unsupported_jetton_wallet_state"
	}
	return ""
}
