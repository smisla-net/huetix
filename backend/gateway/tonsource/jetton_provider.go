package tonsource

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"strings"

	ta "github.com/xssnick/tonutils-go/address"
	"github.com/xssnick/tonutils-go/tvm/cell"
)

const (
	USDTMaster         = "EQCxE6mUtQJKFnGfaROTKOt1lZbDiiX1kCixRv7Nw2Id_sDs"
	USDTDecimals       = 6
	USDTDecoderVersion = "ton-usdt-internal-transfer-v1"
)

var (
	ErrJettonBinding = errors.New("TON USDT owner, wallet or official master did not verify")
	ErrGetMethod     = errors.New("TON get-method did not execute successfully")
)

type JettonBinding struct {
	Owner, Wallet, Master Address
	MCSeqno               uint32
	RootHash              [32]byte
	Profile               string
	issuer                *Client
	seal                  bindingFacts
}
type bindingFacts struct {
	owner, wallet, master Address
	seqno                 uint32
	root                  [32]byte
	profile               string
}

func (b JettonBinding) facts() bindingFacts {
	return bindingFacts{b.Owner, b.Wallet, b.Master, b.MCSeqno, b.RootHash, b.Profile}
}

type JettonWalletProof struct {
	Binding        JettonBinding
	Deployed       bool
	MCSeqno        uint32
	RootHash       [32]byte
	Last           Cursor
	WalletCodeHash [32]byte
	seal           walletFacts
	issued         bool
}
type walletFacts struct {
	binding  bindingFacts
	deployed bool
	seqno    uint32
	root     [32]byte
	last     Cursor
	code     [32]byte
}

func (p JettonWalletProof) facts() walletFacts {
	return walletFacts{p.Binding.facts(), p.Deployed, p.MCSeqno, p.RootHash, p.Last, p.WalletCodeHash}
}

func usdtMasterAddress() Address {
	// The constant is fixed, checksummed and checked by tests. Config/provider
	// data never chooses the master contract for this payment method.
	a, _ := ParseAddress(USDTMaster)
	return a
}

func (c *Client) ResolveUSDTWallet(ctx context.Context, owner Address, b Boundary) (JettonBinding, error) {
	if !c.authorized(owner, b) || b.RootHash == [32]byte{} {
		return JettonBinding{}, ErrConfig
	}
	master := usdtMasterAddress()
	if !master.valid || owner == master {
		return JettonBinding{}, ErrJettonBinding
	}
	ownerCell := cell.BeginCell().MustStoreAddr(ta.NewAddress(0, 0, owner.account[:])).EndCell()
	query := []any{[]any{"tvm.Slice", base64.StdEncoding.EncodeToString(ownerCell.ToBOC())}}
	s, _, e := c.runJettonGetter(ctx, master, b, "get_wallet_address", query)
	if e != nil {
		return JettonBinding{}, e
	}
	if len(s) != 1 {
		return JettonBinding{}, ErrWire
	}
	wallet, e := getterAddress(s[0])
	if e != nil {
		return JettonBinding{}, e
	}
	if wallet == owner || wallet == master {
		return JettonBinding{}, ErrJettonBinding
	}
	v := JettonBinding{Owner: owner, Wallet: wallet, Master: master, MCSeqno: b.MCSeqno, RootHash: b.RootHash, Profile: b.Profile, issuer: c}
	v.seal = v.facts()
	return v, nil
}

// VerifyUSDTWallet checks the actual deployed receiving wallet at a sealed
// boundary; a genuinely not-yet-deployed wallet is not an error or a payment
// proof. If a mapping was restored from PG (no in-process master lookup seal),
// verify its address again once; callers retain the returned Binding/proof
// for use in this process. No account is deployed by these methods.
func (c *Client) VerifyUSDTWallet(ctx context.Context, binding JettonBinding, b Boundary) (JettonWalletProof, error) {
	if !c.authorized(binding.Owner, b) || b.RootHash == [32]byte{} {
		return JettonWalletProof{}, ErrConfig
	}
	if !binding.Wallet.valid || binding.Master != usdtMasterAddress() || binding.Wallet == binding.Owner ||
		binding.Wallet == binding.Master || binding.Profile != b.Profile || binding.MCSeqno == 0 || binding.MCSeqno > b.MCSeqno ||
		binding.RootHash == [32]byte{} || binding.MCSeqno == b.MCSeqno && binding.RootHash != b.RootHash {
		return JettonWalletProof{}, ErrJettonBinding
	}
	if binding.issuer == c {
		if binding.seal != binding.facts() {
			return JettonWalletProof{}, ErrJettonBinding
		}
	} else {
		confirmed, e := c.ResolveUSDTWallet(ctx, binding.Owner, b)
		if e != nil {
			return JettonWalletProof{}, e
		}
		if confirmed.Wallet != binding.Wallet {
			return JettonWalletProof{}, ErrJettonBinding
		}
		binding.issuer = c
		binding.seal = binding.facts()
	}
	a, last, e := c.readAccountV2(ctx, binding.Wallet, b)
	if e != nil {
		return JettonWalletProof{}, e
	}
	p := JettonWalletProof{Binding: binding, MCSeqno: b.MCSeqno, RootHash: b.RootHash, Last: last}
	switch *a.State {
	case "uninitialized":
		if a.Code == nil || a.FrozenHash == nil {
			return JettonWalletProof{}, ErrWire
		}
		if !strIs(a.Code, "") || !strIs(a.FrozenHash, "") || a.Suspended != nil && *a.Suspended {
			return JettonWalletProof{}, ErrJettonBinding
		}
		p.seal = p.facts()
		p.issued = true
		return p, nil
	case "active":
		if a.Suspended != nil && *a.Suspended {
			return JettonWalletProof{}, ErrJettonBinding
		}
	default:
		return JettonWalletProof{}, ErrJettonBinding
	}
	if a.Code == nil || *a.Code == "" || last.Empty() {
		return JettonWalletProof{}, ErrWire
	}
	deployed, e := getterBOC(*a.Code, 64<<10, 256)
	if e != nil {
		return JettonWalletProof{}, e
	}
	stack, walletLast, e := c.runJettonGetter(ctx, binding.Wallet, b, "get_wallet_data", []any{})
	if e != nil {
		return JettonWalletProof{}, e
	}
	if walletLast != last {
		return JettonWalletProof{}, ErrJettonBinding
	}
	if len(stack) != 4 {
		return JettonWalletProof{}, ErrWire
	}
	if _, e = getterBalance(stack[0]); e != nil {
		return JettonWalletProof{}, e
	}
	owner, e := getterAddress(stack[1])
	if e != nil {
		return JettonWalletProof{}, e
	}
	master, e := getterAddress(stack[2])
	if e != nil {
		return JettonWalletProof{}, e
	}
	if owner != binding.Owner || master != binding.Master {
		return JettonWalletProof{}, ErrJettonBinding
	}
	code, e := getterCell(stack[3], 64<<10, 256)
	if e != nil {
		return JettonWalletProof{}, e
	}
	if !sameProgram(deployed, code) {
		return JettonWalletProof{}, ErrJettonBinding
	}
	p.WalletCodeHash = [32]byte(deployed.Hash())
	p.Deployed = true
	p.seal = p.facts()
	p.issued = true
	return p, nil
}

func (c *Client) runJettonGetter(ctx context.Context, a Address, b Boundary, method string, args []any) ([][]json.RawMessage, Cursor, error) {
	if !c.authorized(a, b) || b.RootHash == [32]byte{} {
		return nil, Cursor{}, ErrConfig
	}
	if method != "get_wallet_address" && method != "get_wallet_data" {
		return nil, Cursor{}, ErrConfig
	}
	in := struct {
		Address string `json:"address"`
		Method  string `json:"method"`
		Stack   []any  `json:"stack"`
		Seqno   uint32 `json:"seqno"`
	}{a.Raw(), method, args, b.MCSeqno}
	payload, e := json.Marshal(in)
	if e != nil {
		return nil, Cursor{}, ErrConfig
	}
	var response struct {
		v2Status
		Result *struct {
			Type     *string `json:"@type"`
			ExitCode *int32  `json:"exit_code"`
			Stack    *[][]json.RawMessage
			Block    *v2BlockWire `json:"block_id"`
			Last     *v2LastWire  `json:"last_transaction_id"`
		}
	}
	if e = c.requestPath(ctx, "POST", "/api/v2/runGetMethod", nil, payload, &response); e != nil {
		return nil, Cursor{}, e
	}
	if e = response.requireSuccess(); e != nil {
		return nil, Cursor{}, e
	}
	v := response.Result
	if v == nil || !strIs(v.Type, "smc.runResult") || v.ExitCode == nil {
		return nil, Cursor{}, ErrWire
	}
	if *v.ExitCode != 0 {
		return nil, Cursor{}, ErrGetMethod
	}
	if e = checkV2Block(v.Block, b); e != nil {
		return nil, Cursor{}, e
	}
	last, e := parseV2Last(v.Last)
	if e != nil || last.Empty() || v.Stack == nil {
		return nil, Cursor{}, ErrWire
	}
	return *v.Stack, last, nil
}

func getterCell(w []json.RawMessage, maxBytes int, maxCells uint64) (*cell.Cell, error) {
	var label string
	var value struct{ Bytes *string }
	if len(w) != 2 || json.Unmarshal(w[0], &label) != nil || label != "cell" ||
		json.Unmarshal(w[1], &value) != nil || value.Bytes == nil {
		return nil, ErrWire
	}
	return getterBOC(*value.Bytes, maxBytes, maxCells)
}
func getterBOC(s string, maxBytes int, maxCells uint64) (*cell.Cell, error) {
	data, e := decodeB64(s, maxBytes)
	if e != nil {
		return nil, e
	}
	supported, e := preflightBOCLimit(data, maxCells)
	if e != nil || !supported {
		return nil, ErrWire
	}
	if _, e = cell.OpenBOCView(bytes.NewReader(data), int64(len(data)), cell.BOCViewOptions{BuildIndex: true, ValidateCRC: true}); e != nil {
		return nil, ErrWire
	}
	c, e := cell.FromBOC(data)
	if e != nil {
		return nil, ErrWire
	}
	return c, nil
}
func getterAddress(w []json.RawMessage) (Address, error) {
	c, e := getterCell(w, 256, 1)
	if e != nil {
		return Address{}, e
	}
	s, e := c.BeginParse()
	if e != nil || s.IsSpecial() {
		return Address{}, ErrWire
	}
	a, e := s.LoadAddr()
	if e != nil || s.BitsLeft() != 0 || s.RefsNum() != 0 || !standardAddress(a, false) {
		return Address{}, ErrWire
	}
	return fromBasechain(a), nil
}
func standardAddress(a *ta.Address, allowMasterchain bool) bool {
	return a != nil && a.Type() == ta.StdAddress && a.Anycast() == nil && !a.IsTestnetOnly() && len(a.Data()) == 32 &&
		(a.Workchain() == 0 || allowMasterchain && a.Workchain() == -1)
}
func getterBalance(w []json.RawMessage) (*big.Int, error) {
	var tag, value string
	if len(w) != 2 || json.Unmarshal(w[0], &tag) != nil || tag != "num" || json.Unmarshal(w[1], &value) != nil ||
		!strings.HasPrefix(value, "0x") || len(value) < 3 || len(value) > 32 {
		return nil, ErrWire
	}
	for _, x := range value[2:] {
		if !(x >= '0' && x <= '9' || x >= 'a' && x <= 'f' || x >= 'A' && x <= 'F') {
			return nil, ErrWire
		}
	}
	v, ok := new(big.Int).SetString(value[2:], 16)
	if !ok || v.BitLen() > 120 {
		return nil, ErrWire
	}
	return v, nil
}

// A deployed library-reference code cell commits to the underlying code
// hash. Accept either serialization of that same program, never an alias
// to different code. Store the actual deployed state-code cell hash above.
func sameProgram(x, y *cell.Cell) bool {
	executable := func(c *cell.Cell) bool { return c != nil && (!c.IsSpecial() || c.GetType() == cell.LibraryCellType) }
	if !executable(x) || !executable(y) {
		return false
	}
	if bytes.Equal(x.Hash(), y.Hash()) {
		return true
	}
	return libraryTargets(x, y) || libraryTargets(y, x)
}
func libraryTargets(ref, code *cell.Cell) bool {
	if !ref.IsSpecial() || ref.BitsSize() != 264 || ref.RefsNum() != 0 || code.IsSpecial() {
		return false
	}
	s, e := ref.BeginParse()
	if e != nil {
		return false
	}
	tag, e := s.LoadUInt(8)
	if e != nil || tag != 2 {
		return false
	}
	h, e := s.LoadSlice(256)
	return e == nil && bytes.Equal(h, code.Hash())
}
