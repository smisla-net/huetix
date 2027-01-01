// Package tonpilot is a loopback TON Center fixture, not a financial source.
package tonpilot

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xssnick/tonutils-go/address"
	"github.com/xssnick/tonutils-go/ton/wallet"
	"github.com/xssnick/tonutils-go/tvm/cell"
)

var (
	// Synthetic receiving addresses. No private keys or real transfers.
	ActiveOwner = fixtureWallet()
	EmptyOwner  = "0:" + strings.Repeat("a2", 32)
	Sender      = "0:" + strings.Repeat("b7", 32)
)

func fixtureWallet() string {
	publicKey := ed25519.PublicKey(bytes.Repeat([]byte{0x76}, ed25519.PublicKeySize))
	a, err := wallet.AddressFromPubKey(publicKey, wallet.V4R2, wallet.DefaultSubwallet)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("0:%x", a.Data())
}

func walletCode() string {
	state, err := wallet.GetStateInit(ed25519.PublicKey(bytes.Repeat([]byte{0x76}, ed25519.PublicKeySize)), wallet.V4R2, wallet.DefaultSubwallet)
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(state.Code.Hash())
}

// Friendly provides the test oracle for the same account in TON's alternate
// base64url form; the fixture's canonical state always keys by the raw address.
func Friendly(raw string, bounceable bool) string {
	a, err := address.ParseRawAddr(raw)
	if err != nil {
		panic(err)
	}
	return a.Bounce(bounceable).String()
}

type Variant string

const (
	Active            Variant = "active-v4r2"
	Uninitialized     Variant = "first-uninit-credit"
	Bounced           Variant = "already-bounced"
	UninitNoGas       Variant = "uninit-no-gas"
	UninitBounceable  Variant = "uninit-bounceable"
	FailedVM          Variant = "vm-failed"
	ForeignActiveCode Variant = "arbitrary-active-code"
	Service           Variant = "non-payment-service-entry"
	JettonReceipt     Variant = "jetton-receiving-wallet"
)

type Input struct {
	Account         string
	Value           string // native value on the receiving message; for jettons gas only
	Memo            string
	Variant         Variant
	At              time.Time
	SnakeAt         int
	MissingBodyHash bool
	WrongBodyHash   bool
	Body            *cell.Cell // nil uses op0 Memo except for the service variant
}

type Ref struct {
	LT   uint64
	Hash string // base64, as exposed by TON Center
	MC   int
}

func (r Ref) HexHash() string {
	h, _ := base64.StdEncoding.DecodeString(r.Hash)
	return hex.EncodeToString(h)
}

type historyEntry struct {
	ref  Ref
	wire map[string]any
}

type Call struct {
	Path, Account, LT, EndLT, Hash string
	Seqno                          int
}

// History is a thread-safe model of account history, not a shortcut into the
// Huetix inbox. Only its HTTP wire is visible to the application.
type History struct {
	mu          sync.Mutex
	index       int
	accounts    map[string][]historyEntry // ascending for insertion; history responses are descending
	hidden      map[string]map[uint64]bool
	faults      map[string]int // "*" or exact watched account; controls independent source errors
	proofStatus int
	retryAfter  string
	requests    []Call
}

func NewHistory() *History {
	return &History{
		index:    90_000_000,
		accounts: map[string][]historyEntry{ActiveOwner: {}, EmptyOwner: {}},
		hidden:   make(map[string]map[uint64]bool), faults: make(map[string]int),
	}
}

func digest(parts ...any) string {
	h := sha256.Sum256([]byte(fmt.Sprint(parts...)))
	return base64.StdEncoding.EncodeToString(h[:])
}

func stringLT(value uint64) string { return strconv.FormatUint(value, 10) }

func Comment(memo string, splitAt int) *cell.Cell {
	body := cell.BeginCell().MustStoreUInt(0, 32)
	if splitAt > 0 && splitAt < len(memo) {
		return body.MustStoreSlice([]byte(memo[:splitAt]), uint(splitAt)*8).
			MustStoreRef(cell.BeginCell().MustStoreSlice([]byte(memo[splitAt:]), uint(len(memo)-splitAt)*8).EndCell()).EndCell()
	}
	return body.MustStoreSlice([]byte(memo), uint(len(memo))*8).EndCell()
}

// JettonBody encodes the official internal_transfer payload. The ref or inline
// forward payload is independent of the gas/value that goes on in_msg.value.
func JettonBody(raw *big.Int, memo string, splitAt int, byRef bool, queryID, forwardTON uint64) *cell.Cell {
	from, err := address.ParseRawAddr(Sender)
	if err != nil {
		panic(err)
	}
	b := cell.BeginCell().MustStoreUInt(0x178d4519, 32).MustStoreUInt(queryID, 64).
		MustStoreBigCoins(raw).MustStoreAddr(from).MustStoreAddr(from).
		MustStoreBigCoins(new(big.Int).SetUint64(forwardTON)).MustStoreBoolBit(byRef)
	comment := Comment(memo, splitAt)
	if byRef {
		return b.MustStoreRef(comment).EndCell()
	}
	return b.MustStoreBuilder(comment.ToBuilder()).EndCell()
}

func (f *History) Append(in Input) Ref {
	f.mu.Lock()
	defer f.mu.Unlock()
	if in.At.IsZero() {
		in.At = time.Now().UTC()
	}
	if in.Value == "" {
		in.Value = "1000000000"
	}
	prev := Ref{Hash: base64.StdEncoding.EncodeToString(make([]byte, 32))}
	history := f.accounts[in.Account]
	if n := len(history); n > 0 {
		prev = history[n-1].ref
	}
	f.index++
	// Keep the high bits observable: rounding through IEEE-754 would merge
	// distinct cursors at this synthetic height.
	lt := uint64(9007199254740993) + uint64(f.index-90_000_000)*1001
	ref := Ref{LT: lt, Hash: digest("receive:", in.Account, ":", lt), MC: f.index}
	description := map[string]any{
		"type": "ord", "aborted": false, "destroyed": false, "credit_first": true,
		"credit_ph":  map[string]any{"credit": in.Value},
		"compute_ph": map[string]any{"skipped": false, "success": true, "exit_code": 0},
	}
	statusBefore, statusAfter := "active", "active"
	code, bounce, bounced := walletCode(), false, false
	switch in.Variant {
	case Uninitialized, UninitNoGas, UninitBounceable:
		statusBefore, statusAfter, code = "uninit", "uninit", ""
		if len(history) == 0 {
			statusBefore = "nonexist"
		}
		description["aborted"] = true
		reason := "no_state"
		if in.Variant == UninitNoGas {
			reason = "no_gas"
		}
		bounce = in.Variant == UninitBounceable
		description["compute_ph"] = map[string]any{"skipped": true, "reason": reason}
	case Bounced:
		bounced = true
	case FailedVM:
		description["aborted"] = true
		description["compute_ph"] = map[string]any{"skipped": false, "success": false, "exit_code": 48}
	case ForeignActiveCode:
		code = digest("unapproved forwarding contract")
	case Active, Service:
	case JettonReceipt:
		// The USDT receiving wallet is not a standard native wallet.
		code = digest("synthetic jetton-wallet code")
	default:
		panic("unknown history fixture variant")
	}
	body := in.Body
	if body == nil && in.Variant != Service {
		body = Comment(in.Memo, in.SnakeAt)
	}
	accountState := func(status string) map[string]any {
		row := map[string]any{"account_status": status, "balance": in.Value, "hash": digest("state:", in.Account, ":", status, ":", lt), "code_hash": nil}
		if code != "" {
			row["code_hash"] = code
		}
		return row
	}
	var message any
	if body != nil {
		op := "0x00000000"
		if in.Variant == JettonReceipt {
			op = "0x178d4519"
		}
		content := map[string]any{"body": base64.StdEncoding.EncodeToString(body.ToBOC()), "decoded": nil}
		if !in.MissingBodyHash {
			content["hash"] = base64.StdEncoding.EncodeToString(body.Hash())
			if in.WrongBodyHash {
				content["hash"] = digest("wrong advertised BoC root")
			}
		}
		message = map[string]any{
			"hash": digest("inbound:", in.Account, ":", lt), "source": Sender, "destination": in.Account,
			"created_lt": stringLT(lt - 1), "created_at": strconv.FormatInt(in.At.Unix(), 10), "value": in.Value,
			"ihr_disabled": true, "bounce": bounce, "bounced": bounced, "opcode": op,
			"message_content": content,
		}
	}
	if body == nil { // Non-payment outgoing/service account history is still required for continuity.
		delete(description, "credit_ph")
	}
	row := map[string]any{
		"account": in.Account, "hash": ref.Hash, "lt": stringLT(lt), "now": in.At.Unix(),
		"prev_trans_hash": prev.Hash, "prev_trans_lt": stringLT(prev.LT),
		"orig_status": statusBefore, "end_status": statusAfter,
		"mc_block_seqno": ref.MC, "block_ref": map[string]any{"workchain": 0, "shard": "8000000000000000", "seqno": ref.MC - 100},
		"emulated": false, "finality": "finalized", "description": description, "in_msg": message, "out_msgs": []any{},
		"account_state_before": accountState(statusBefore), "account_state_after": accountState(statusAfter), "total_fees": "123456",
	}
	f.accounts[in.Account] = append(history, historyEntry{ref: ref, wire: row})
	return ref
}

// Hide models an incomplete page from the indexer. Later transactions keep
// pointing to that predecessor; they are not edited to conceal the gap.
func (f *History) Hide(account string, lt uint64, hidden bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hidden[account] == nil {
		f.hidden[account] = make(map[uint64]bool)
	}
	f.hidden[account][lt] = hidden
}

func (f *History) Fault(account string, status int, retryAfter string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.faults[account] = status
	f.retryAfter = retryAfter
}

func (f *History) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.requests...)
}

func (f *History) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	respond := func(status int, body any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	fail := func(status int, why string) { respond(status, map[string]string{"error": why}) }
	if r.URL.Path == "/api/v2/getAddressInformation" {
		f.serveAddressProof(w, r)
		return
	}
	if r.Method != http.MethodGet {
		fail(405, "expected GET")
		return
	}
	q := r.URL.Query()
	a := strings.ToLower(q.Get("account"))
	f.requests = append(f.requests, Call{Path: r.URL.Path, Account: a, LT: q.Get("lt"), EndLT: q.Get("end_lt"), Hash: q.Get("hash")})
	status := f.faults[a]
	if broad := f.faults["*"]; broad != 0 {
		status = broad
	}
	if status != 0 {
		if (status == 429 || status == 503) && f.retryAfter != "" {
			w.Header().Set("Retry-After", f.retryAfter)
		}
		fail(status, "synthetic index unavailable")
		return
	}
	switch r.URL.Path {
	case "/api/v3/masterchainInfo":
		masterBlock := func(index int) map[string]any {
			return map[string]any{
				"workchain": -1, "shard": "8000000000000000", "seqno": index, "global_id": -239,
				"gen_utime": strconv.FormatInt(time.Now().UTC().Unix(), 10),
				"root_hash": digest("master root:", index), "file_hash": digest("master file:", index),
			}
		}
		respond(200, map[string]any{"first": masterBlock(1), "last": masterBlock(f.index)})
	case "/api/v3/transactions":
		_, known := f.accounts[a]
		if !known || a == "" || len(q["account"]) != 1 || !querySubset(q) {
			fail(400, "expected a single watched account and bounded keyset history")
			return
		}
		limit, err := strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 1000 || (q.Get("sort") != "" && q.Get("sort") != "desc") {
			fail(400, "invalid transactions pagination")
			return
		}
		var start, end, exact uint64
		if parseBound(q, "start_lt", &start) != nil || parseBound(q, "end_lt", &end) != nil || parseBound(q, "lt", &exact) != nil {
			fail(400, "invalid LT bound")
			return
		}
		h := q.Get("hash")
		result := []map[string]any{}
		rows := f.accounts[a]
		for i := len(rows) - 1; i >= 0 && len(result) < limit; i-- {
			row := rows[i]
			lt := row.ref.LT
			if f.hidden[a][lt] || (start != 0 && lt < start) || (end != 0 && lt > end) ||
				(exact != 0 && lt != exact) || (h != "" && h != row.ref.Hash && h != row.ref.HexHash()) {
				continue
			}
			result = append(result, row.wire)
		}
		respond(200, map[string]any{"transactions": result, "address_book": map[string]any{}, "metadata": map[string]any{}})
	default:
		fail(404, "not a fixture endpoint")
	}
}

func querySubset(q url.Values) bool {
	for key, values := range q {
		if len(values) != 1 {
			return false
		}
		switch key {
		case "account", "limit", "sort", "start_lt", "end_lt", "lt", "hash":
		default:
			// Offset-based pagination can skip obligations while history moves.
			return false
		}
	}
	return true
}

func parseBound(q url.Values, key string, out *uint64) error {
	if !q.Has(key) {
		return nil
	}
	value, err := strconv.ParseUint(q.Get(key), 10, 64)
	*out = value
	return err
}

// ReplaceMemo intentionally contradicts an already published finalized
// transaction. This fault injection must never be used for real TON URLs.
func (f *History) ReplaceMemo(account string, ref Ref, memo string, publishHash bool) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, row := range f.accounts[account] {
		if row.ref != ref {
			continue
		}
		message, ok := row.wire["in_msg"].(map[string]any)
		if !ok {
			return false
		}
		content := message["message_content"].(map[string]any)
		body := Comment(memo, 0)
		content["body"] = base64.StdEncoding.EncodeToString(body.ToBOC())
		if publishHash {
			content["hash"] = base64.StdEncoding.EncodeToString(body.Hash())
		} else {
			delete(content, "hash")
		}
		return true
	}
	return false
}

func (f *History) serveAddressProof(w http.ResponseWriter, r *http.Request) {
	fail := func(status int, why string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": why})
	}
	if r.Method != http.MethodGet {
		fail(405, "expected GET")
		return
	}
	q := r.URL.Query()
	if len(q) != 2 || len(q["address"]) != 1 || len(q["seqno"]) != 1 {
		fail(400, "expected exact address and masterchain seqno")
		return
	}
	seqno, err := strconv.Atoi(q.Get("seqno"))
	account := strings.ToLower(q.Get("address"))
	f.requests = append(f.requests, Call{Path: r.URL.Path, Account: account, Seqno: seqno})
	if f.proofStatus != 0 {
		if f.proofStatus == 429 || f.proofStatus == 503 {
			w.Header().Set("Retry-After", "1")
		}
		fail(f.proofStatus, "synthetic account proof unavailable")
		return
	}
	if status := f.faults["*"]; status != 0 {
		fail(status, "synthetic account proof unavailable")
		return
	}
	if status := f.faults[account]; status != 0 {
		fail(status, "synthetic account proof unavailable")
		return
	}
	rows, known := f.accounts[account]
	if err != nil || !known || seqno < 90_000_000 || seqno > f.index {
		fail(400, "expected known account, pinned indexed masterchain seqno")
		return
	}
	last := Ref{Hash: base64.StdEncoding.EncodeToString(make([]byte, 32))}
	state, code := "uninitialized", ""
	var balance any = 0
	for i := len(rows) - 1; i >= 0; i-- {
		row := rows[i]
		if row.ref.MC > seqno {
			continue
		}
		last = row.ref
		if row.wire["end_status"] == "active" {
			state, code, balance = "active", walletCode(), "1000000"
		}
		break
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{
		"@type": "raw.fullAccountState", "state": state, "code": code, "data": "", "frozen_hash": "", "balance": balance,
		"last_transaction_id": map[string]any{"@type": "internal.transactionId", "lt": stringLT(last.LT), "hash": last.Hash},
		"block_id": map[string]any{"@type": "ton.blockIdExt", "workchain": -1, "shard": "-9223372036854775808", "seqno": seqno,
			"root_hash": digest("master root:", seqno), "file_hash": digest("master file:", seqno)},
		"sync_utime": time.Now().UTC().Unix(), "suspended": false,
	}})
}

// FaultAddressProof leaves V3 history healthy while blocking only the explicit
// evidence of an undeployed account needed to issue B's first invoice.
func (f *History) FaultAddressProof(status int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.proofStatus = status
}
