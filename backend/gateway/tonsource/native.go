package tonsource

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"sync"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/tonmemo"
	"github.com/xssnick/tonutils-go/ton/wallet"
	"github.com/xssnick/tonutils-go/tvm/cell"
)

const (
	NativeDecoderVersion = "ton-native-op0-v1"
	NativeActive         = "active_wallet"
	NativeUninit         = "uninit_credit"
)

// ErrNativeBeforeCode identifies a payable-shaped active receipt whose
// before-code evidence is absent. Other wire errors cannot use this recovery.
var ErrNativeBeforeCode = fmt.Errorf("%w: native before-code evidence missing", ErrWire)

type NativeObservation struct {
	BodyRoot    [32]byte
	Transaction Transaction
	RawAmount   string
	Memo        []byte
	Mode        string
	Review      string
}

func (o NativeObservation) Eligible() bool {
	return o.Review == "" && o.BodyRoot != [32]byte{} && (o.Mode == NativeActive || o.Mode == NativeUninit)
}

var standardWallets = sync.OnceValue(func() map[[32]byte]bool {
	result := map[[32]byte]bool{}
	for _, version := range []wallet.VersionConfig{wallet.V4R1, wallet.V4R2, wallet.ConfigV5R1Final{NetworkGlobalID: GlobalID, Workchain: 0}} {
		state, e := wallet.GetStateInit(make(ed25519.PublicKey, ed25519.PublicKeySize), version, wallet.DefaultSubwallet)
		if e == nil && state.Code != nil {
			result[[32]byte(state.Code.Hash())] = true
		}
	}
	return result
})

// SupportsNativeWallet binds the allowed code to both sides of this actual
// receiving transaction; current wallet metadata does not prove past code.
func (t Transaction) SupportsNativeWallet() bool {
	return t.OrigStatus == "active" && t.EndStatus == "active" && t.BeforeCodeHash == t.AfterCodeHash && standardWallets()[t.BeforeCodeHash]
}
func is(v *bool, want bool) bool      { return v != nil && *v == want }
func NativeInvoiceMemo(m []byte) bool { return tonmemo.Valid(string(m)) }

// DecodeNative does not compare an invoice amount or transition an order.
// The optional external qualifier can only narrow the transaction-bound SDK
// code check. Uninit has a different, credit-only exception.
func DecodeNative(tx Transaction, owner Address, supportedActiveWallet bool) (NativeObservation, error) {
	o := NativeObservation{Transaction: tx}
	review := func(reason string) (NativeObservation, error) { o.Review = reason; return o, nil }
	if !tx.finalized || !owner.valid || tx.Account != owner {
		return o, ErrUnfinalized
	}
	m := tx.Inbound
	if m == nil || m.Source == "" {
		return review("not_internal_payment")
	}
	o.RawAmount = m.Value
	if m.Destination != owner {
		return review("wrong_destination")
	}
	if m.Bounce == nil || m.Bounced == nil {
		return o, ErrWire
	}
	if *m.Bounced {
		return review("bounced")
	}
	value, e := rawUnits(m.Value)
	if e != nil {
		return o, e
	}
	if value.Sign() == 0 {
		return review("zero_amount")
	}
	d := tx.Description
	if d.Type != "ord" {
		return review("not_ordinary")
	}
	if tx.Outgoing != 0 || !missing(d.Bounce) && !null(d.Bounce) {
		return review("outgoing_or_bounce_phase")
	}
	if d.Aborted == nil || d.Destroyed == nil {
		return o, ErrWire
	}
	if *d.Destroyed {
		return review("account_destroyed")
	}
	// Credit/compute absence is explicit non-evidence, not generic success.
	if d.Credit == nil {
		return review("no_positive_credit")
	}
	if d.Credit.Amount == nil {
		return o, ErrWire
	}
	credit, e := rawUnits(*d.Credit.Amount)
	if e != nil {
		return o, e
	}
	if credit.Sign() == 0 {
		return review("no_positive_credit")
	}
	if d.Compute == nil || d.Compute.Skipped == nil {
		return o, ErrWire
	}
	var mode string
	if tx.OrigStatus == "active" && tx.EndStatus == "active" {
		if *d.Aborted || *d.Compute.Skipped {
			return review("compute_failed")
		}
		if d.Compute.Success == nil || d.Compute.ExitCode == nil {
			return o, ErrWire
		}
		if !*d.Compute.Success || *d.Compute.ExitCode != 0 && *d.Compute.ExitCode != 1 {
			return review("compute_failed")
		}
		if p := d.Action; p != nil {
			if p.Valid == nil || p.Success == nil || p.NoFunds == nil || p.ResultCode == nil {
				return o, ErrWire
			}
			if !*p.Valid || !*p.Success || *p.NoFunds || *p.ResultCode != 0 {
				return review("action_failed")
			}
		}
		// Set the mode only after confirming an exact native comment below.
		mode = NativeActive
	} else if (tx.OrigStatus == "uninit" || tx.OrigStatus == "nonexist") && tx.EndStatus == "uninit" && !(*m.Bounce) && *d.Compute.Skipped && d.Action == nil {
		if d.Compute.Reason == nil {
			return o, ErrWire
		}
		if *d.Compute.Reason != "no_state" {
			return review("unsupported_uninit_compute")
		}
		if d.Compute.Success != nil && *d.Compute.Success || d.Compute.ExitCode != nil {
			return review("contradictory_uninit_compute")
		}
		mode = NativeUninit
	} else {
		return review("unsupported_execution")
	}
	memo, reason, e := nativeComment(m)
	if e != nil {
		return o, e
	}
	o.Memo = memo
	if reason != "" {
		return review(reason)
	}
	if !NativeInvoiceMemo(memo) {
		return review("not_invoice_memo")
	}
	if mode == NativeActive {
		if tx.AfterCodeHash == [32]byte{} {
			return o, ErrWire
		}
		if tx.BeforeCodeHash == [32]byte{} {
			return o, ErrNativeBeforeCode
		}
		if !supportedActiveWallet || !tx.SupportsNativeWallet() {
			return review("unsupported_active_wallet")
		}
	}
	// The same body used for the memo must have a definite, verified root.
	o.BodyRoot, e = CanonicalNativeBodyHash(tx)
	if e != nil {
		return o, e
	}
	if o.BodyRoot == [32]byte{} {
		return o, ErrWire
	}
	o.Mode = mode
	return o, nil
}

// CanonicalNativeBodyHash derives identity from the SDK-decoded cell even
// when TON Center supplies no optional hash. An advertised hash must agree.
// Zero/nil is only an absent body or deliberately unsupported resource shape;
// such a transaction cannot become a native payment without a definite root.
func CanonicalNativeBodyHash(tx Transaction) ([32]byte, error) {
	var zero [32]byte
	if !tx.finalized {
		return zero, ErrUnfinalized
	}
	root, _, _, err := verifiedBody(tx.Inbound)
	if err != nil || root == nil {
		return zero, err
	}
	return [32]byte(root.Hash()), nil
}

func verifiedBody(m *Message) (*cell.Cell, int, string, error) {
	if m == nil {
		return nil, 0, "missing_body", nil
	}
	if m.Body == "" {
		if m.BodyHash != [32]byte{} {
			return nil, 0, "", ErrWire
		}
		return nil, 0, "missing_body", nil
	}
	const maxBody = 4 << 10
	if len(m.Body) > base64.StdEncoding.EncodedLen(maxBody) {
		return nil, 0, "unsupported_boc_size", nil
	}
	data, e := decodeB64(m.Body, maxBody)
	if e != nil {
		return nil, 0, "", e
	}
	supported, e := preflightBOC(data)
	if e != nil {
		return nil, 0, "", e
	}
	if !supported {
		return nil, 0, "unsupported_boc_shape", nil
	}
	view, e := cell.OpenBOCView(bytes.NewReader(data), int64(len(data)), cell.BOCViewOptions{BuildIndex: true, ValidateCRC: true})
	if e != nil {
		return nil, 0, "", ErrWire
	}
	root, e := cell.FromBOC(data)
	if e != nil || m.BodyHash != [32]byte{} && !bytes.Equal(root.Hash(), m.BodyHash[:]) {
		return nil, 0, "", ErrWire
	}
	return root, int(view.Cells()), "", nil
}

func nativeComment(m *Message) ([]byte, string, error) {
	root, count, reason, e := verifiedBody(m)
	if e != nil {
		return nil, "", e
	}
	if reason == "missing_body" {
		return nil, "", ErrWire
	}
	if root == nil {
		return nil, reason, nil
	}
	cur, e := root.BeginParse()
	if e != nil {
		return nil, "", ErrWire
	}
	memo, reason, e := commentCell(cur, count)
	if e != nil || reason != "" {
		return memo, reason, e
	}
	// Upstream decoded metadata is not evidence. A known contradictory
	// decoded text representation is rejected rather than used as a fallback.
	if !missing(m.decoded) && !null(m.decoded) {
		var decoded struct {
			Type          string
			TLType        string `json:"@type"`
			Comment, Text *string
		}
		if json.Unmarshal(m.decoded, &decoded) == nil && (decoded.Type == "text_comment" || decoded.TLType == "text_comment") {
			if decoded.Comment != nil && *decoded.Comment != string(memo) || decoded.Text != nil && *decoded.Text != string(memo) {
				return memo, "decoded_body_mismatch", nil
			}
		}
	}
	return memo, "", nil
}

func commentCell(cur *cell.Slice, count int) ([]byte, string, error) {
	if cur.IsSpecial() {
		return nil, "unsupported_boc_shape", nil
	}
	if cur.BitsLeft() == 0 && cur.RefsNum() == 0 {
		return nil, "missing_memo", nil
	}
	if cur.BitsLeft() < 32 {
		return nil, "unsupported_opcode", nil
	}
	op, e := cur.LoadUInt(32)
	if e != nil || op != 0 {
		return nil, "unsupported_opcode", nil
	}
	var memo []byte
	for depth := 0; ; depth++ {
		bits := cur.BitsLeft()
		if depth >= 8 || cur.IsSpecial() || bits%8 != 0 || cur.RefsNum() > 1 || len(memo)+int(bits/8) > 256 {
			return nil, "invalid_snake", nil
		}
		piece, e := cur.LoadSlice(bits)
		if e != nil {
			return nil, "invalid_snake", nil
		}
		memo = append(memo, piece...)
		if cur.RefsNum() == 0 {
			if depth+1 != count {
				return nil, "unsupported_boc_shape", nil
			}
			break
		}
		cur, e = cur.LoadRef()
		if e != nil {
			return nil, "invalid_snake", nil
		}
		if cur.BitsLeft() == 0 {
			return nil, "invalid_snake", nil
		}
	}
	if len(memo) == 0 {
		return nil, "missing_memo", nil
	}
	if !utf8.Valid(memo) {
		return nil, "nontext_memo", nil
	}

	return memo, "", nil
}

// preflightBOC bounds declared roots/cells before either SDK parser can
// allocate from them. The SDK still owns all actual BoC decoding, checked
// sizes, checksum, cell topology, depths, and serialized hashes.
func preflightBOC(data []byte) (bool, error) { return preflightBOCLimit(data, 16) }
func preflightBOCLimit(data []byte, maxCells uint64) (bool, error) {
	if len(data) < 10 {
		return false, ErrWire
	}
	switch binary.BigEndian.Uint32(data[:4]) {
	case 0xb5ee9c72, 0x68ff65f3, 0xacc3a728:
	default:
		return false, ErrWire
	}
	refs, offset := int(data[4]&7), int(data[5])
	if refs < 1 || refs > 4 || offset < 1 || offset > 8 || len(data) < 6+3*refs+offset {
		return false, ErrWire
	}
	pos := 6
	read := func(n int) uint64 {
		var v uint64
		for _, b := range data[pos : pos+n] {
			v = v<<8 | uint64(b)
		}
		pos += n
		return v
	}
	cells, roots, absent, size := read(refs), read(refs), read(refs), read(offset)
	if cells == 0 || roots == 0 || roots > cells || absent > cells-roots || size < uint64(cells)*2 || size > uint64(len(data)-pos) {
		return false, ErrWire
	}
	return cells <= maxCells && roots == 1 && absent == 0, nil
}
