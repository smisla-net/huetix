package tonsource

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"testing"

	ta "github.com/xssnick/tonutils-go/address"
	"github.com/xssnick/tonutils-go/tvm/cell"
)

func addrTL(a Address) *ta.Address { return ta.NewAddress(0, 0, a.account[:]) }
func stackCell(c *cell.Cell) []any {
	return []any{"cell", map[string]any{"bytes": base64.StdEncoding.EncodeToString(c.ToBOC())}}
}
func addrCell(a Address) *cell.Cell { return cell.BeginCell().MustStoreAddr(addrTL(a)).EndCell() }
func t3Amount(v int64) *big.Int     { return big.NewInt(v) }
func incomingJetton(from Address, memo string, byRef bool, forward int64, extraBit bool) *cell.Cell {
	b := cell.BeginCell().MustStoreUInt(usdtInternalTransfer, 32).MustStoreUInt(190, 64).MustStoreBigCoins(t3Amount(9_876_543)).
		MustStoreAddr(addrTL(from)).MustStoreAddr(nil).MustStoreBigCoins(t3Amount(forward)).MustStoreBoolBit(byRef)
	if byRef {
		if extraBit {
			b.MustStoreBoolBit(true)
		}
		return b.MustStoreRef(validBOC(memo, true)).EndCell()
	}
	return b.MustStoreUInt(0, 32).MustStoreSlice([]byte(memo), uint(len(memo))*8).EndCell()
}
func jettonRow(a Address, code *cell.Cell, body *cell.Cell, notification bool) map[string]any {
	r := rowFor(a, headLT, 10, headLT-2, 9, false)
	r["orig_status"] = "uninit"
	r["in_msg"].(map[string]any)["source"] = "0:" + strings.Repeat("c3", 32)
	r["end_status"] = "active"
	r["description"] = map[string]any{"type": "ord", "aborted": false, "destroyed": false,
		"compute_ph": map[string]any{"skipped": false, "success": true, "exit_code": 0},
		"action":     map[string]any{"valid": true, "success": true, "no_funds": false, "result_code": 0}}
	r["account_state_after"] = map[string]any{"code_hash": base64.StdEncoding.EncodeToString(code.Hash())}
	if notification {
		r["out_msgs"] = []any{map[string]any{"hash": hashString(69), "opcode": "0x7362d09c"}}
	}
	withBody(r, body)
	return r
}

type jettonFixture struct {
	owner, wallet, master                 Address
	code                                  *cell.Cell
	cfg                                   *Client
	deployed                              bool
	alter                                 string
	getterCalls, stateCalls, historyCalls int
}

func setupJetton(t *testing.T) *jettonFixture {
	t.Helper()
	j := &jettonFixture{owner: fixtureAddress(t), master: usdtMasterAddress(), code: cell.BeginCell().MustStoreUInt(0x42, 8).EndCell()}
	w, e := ParseAddress("0:" + strings.Repeat("b2", 32))
	if e != nil {
		t.Fatal(e)
	}
	j.wallet = w
	j.cfg = fixture(t, "", 5, func(w http.ResponseWriter, r *http.Request) {
		var out any
		response := stateV2()
		info := response["result"].(map[string]any)
		block := info["block_id"].(map[string]any)
		switch r.URL.Path {
		case "/api/v3/masterchainInfo":
			b := wireBoundary()
			b["last"].(map[string]any)["file_hash"] = hashString(101)
			out = b
		case "/api/v2/getAddressInformation":
			j.stateCalls++
			if r.Method != http.MethodGet || r.URL.Query().Get("address") != j.wallet.Raw() || r.URL.Query().Get("seqno") != "322" {
				t.Errorf("unexpected get account %+v", r.URL.Query())
			}
			if j.deployed {
				info["state"] = "active"
				info["code"] = base64.StdEncoding.EncodeToString(j.code.ToBOC())
				info["last_transaction_id"] = map[string]any{"@type": "internal.transactionId", "lt": strconv.FormatUint(headLT, 10), "hash": hashString(10)}
			}
			out = response
		case "/api/v2/runGetMethod":
			j.getterCalls++
			var got struct {
				Address, Method string
				Stack           [][]string
				Seqno           uint32
			}
			e := json.NewDecoder(r.Body).Decode(&got)
			if e != nil || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || got.Seqno != 322 {
				t.Errorf("unexpected getter %+v %v", got, e)
			}
			method := map[string]any{"@type": "smc.runResult", "exit_code": 0, "block_id": block,
				"last_transaction_id": map[string]any{"@type": "internal.transactionId", "lt": strconv.FormatUint(headLT, 10), "hash": hashString(10)}}
			switch got.Method {
			case "get_wallet_address":
				if got.Address != j.master.Raw() || len(got.Stack) != 1 || len(got.Stack[0]) != 2 || got.Stack[0][0] != "tvm.Slice" {
					t.Errorf("wrong master derivation call %+v", got)
				}
				c, e := getterBOC(got.Stack[0][1], 256, 1)
				if e != nil {
					t.Error(e)
				} else if sl, e := c.BeginParse(); e != nil {
					t.Error(e)
				} else if a, e := sl.LoadAddr(); e != nil || senderRaw(a) != j.owner.Raw() {
					t.Errorf("wrong derivation owner %+v %v", a, e)
				}
				method["stack"] = []any{stackCell(addrCell(j.wallet))}
				if j.alter == "wrong getter anchor" {
					block["root_hash"] = hashString(99)
				}
			case "get_wallet_data":
				if got.Address != j.wallet.Raw() || len(got.Stack) != 0 || !j.deployed {
					t.Errorf("wrong wallet data call %+v", got)
				}
				owner, master, code := j.owner, j.master, j.code
				if j.alter == "fake master" {
					master = j.wallet
				}
				if j.alter == "fake owner" {
					owner = j.master
				}
				if j.alter == "fake code" {
					code = cell.BeginCell().MustStoreUInt(0x99, 8).EndCell()
				}
				if j.alter == "getter exit" {
					method["exit_code"] = 48
				}
				method["stack"] = []any{[]any{"num", "0x96b43f"}, stackCell(addrCell(owner)), stackCell(addrCell(master)), stackCell(code)}
			default:
				t.Errorf("unexpected experimental getter %q", got.Method)
			}
			out = map[string]any{"ok": true, "result": method}
		case "/api/v3/transactions":
			j.historyCalls++
			if r.URL.Query().Get("account") != j.wallet.Raw() {
				t.Errorf("scanned owner/sender instead of recipient jetton wallet %v", r.URL.Query())
			}
			rows := []any{}
			if j.deployed {
				rows = append(rows, jettonRow(j.wallet, j.code, incomingJetton(j.owner, testMemo, false, 0, false), false))
			}
			out = map[string]any{"transactions": rows}
		default:
			t.Error(r.URL.Path)
			w.WriteHeader(404)
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	return j
}
func TestOfficialMasterDerivesPredeploymentAndForwardZeroReceivesUSDT(t *testing.T) {
	j := setupJetton(t)
	ctx := context.Background()
	b, e := j.cfg.Boundary(ctx)
	if e != nil {
		t.Fatal(e)
	}
	bind, e := j.cfg.ResolveUSDTWallet(ctx, j.owner, b)
	if e != nil || bind.Wallet != j.wallet || bind.Master != j.master || bind.MCSeqno != b.MCSeqno {
		t.Fatal(bind, e)
	}
	if j.stateCalls != 0 || j.getterCalls != 1 {
		t.Fatal("derivation coupled to deployment", j.stateCalls, j.getterCalls)
	}
	proof, e := j.cfg.VerifyUSDTWallet(ctx, bind, b)
	if e != nil || proof.Deployed || j.getterCalls != 1 {
		t.Fatal("getter on unborn wallet", proof, e)
	}
	if _, found, e := j.cfg.Head(ctx, bind.Wallet, b); e != nil || found {
		t.Fatal("expected empty predeployment history", found, e)
	}
	j.deployed = true
	proof, e = j.cfg.VerifyUSDTWallet(ctx, bind, b)
	if e != nil || !proof.Deployed || proof.WalletCodeHash != [32]byte(j.code.Hash()) || j.getterCalls != 2 {
		t.Fatal(proof, e, j.getterCalls)
	}
	tx, found, e := j.cfg.Head(ctx, bind.Wallet, b)
	if e != nil || !found {
		t.Fatal(found, e)
	}
	obs, e := DecodeUSDT(tx, proof)
	if e != nil || !obs.Eligible() || obs.RawAmount != "9876543" || tx.Inbound.Value == "9876543" || obs.ForwardTONRaw != "0" ||
		obs.QueryID != 190 || string(obs.Memo) != testMemo || obs.BodyRoot != tx.Inbound.BodyHash || tx.Outgoing != 0 || j.historyCalls != 2 {
		t.Fatal(obs, e, tx.Outgoing)
	}
}
func TestOfficialUSDTBindingRejectsWrongOwnerMasterWalletCodeOrChain(t *testing.T) {
	for _, mode := range []string{"fake master", "fake owner", "fake code", "getter exit", "wrong getter anchor", "tampered mapping"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			j := setupJetton(t)
			b, e := j.cfg.Boundary(ctx)
			if e != nil {
				t.Fatal(e)
			}
			if mode == "wrong getter anchor" {
				j.alter = mode
				if _, e = j.cfg.ResolveUSDTWallet(ctx, j.owner, b); !errors.Is(e, ErrUnfinalized) {
					t.Fatal(e)
				}
				return
			}
			bind, e := j.cfg.ResolveUSDTWallet(ctx, j.owner, b)
			if e != nil {
				t.Fatal(e)
			}
			j.deployed = true
			j.alter = mode
			want := ErrJettonBinding
			if mode == "getter exit" {
				want = ErrGetMethod
			}
			if mode == "tampered mapping" {
				bind.Wallet = j.owner
			}
			if p, e := j.cfg.VerifyUSDTWallet(ctx, bind, b); !errors.Is(e, want) || p.Deployed {
				t.Fatal(p, e)
			}
		})
	}
}
func TestUSDTReadonlyReceiptRejectsSenderSuccessAndServiceInsteadOfReceiving(t *testing.T) {
	j := setupJetton(t)
	ctx := context.Background()
	b, e := j.cfg.Boundary(ctx)
	if e != nil {
		t.Fatal(e)
	}
	bind, e := j.cfg.ResolveUSDTWallet(ctx, j.owner, b)
	if e != nil {
		t.Fatal(e)
	}
	j.deployed = true
	proof, e := j.cfg.VerifyUSDTWallet(ctx, bind, b)
	if e != nil {
		t.Fatal(e)
	}
	cases := []struct {
		name  string
		alter func(map[string]any)
		want  string
		err   error
	}{
		{"ref positive with service notification", func(r map[string]any) {}, "", nil},
		{"sender trusted receipt is not wallet", func(r map[string]any) {
			r["account"] = j.owner.Raw()
			r["in_msg"].(map[string]any)["destination"] = j.owner.Raw()
		}, "", ErrJettonBinding},
		{"recipient failed despite sender success", func(r map[string]any) {
			p := r["description"].(map[string]any)
			p["aborted"] = true
			p["compute_ph"] = map[string]any{"skipped": false, "success": false, "exit_code": 48}
		}, "jetton_compute_failed", nil},
		{"native no_state exception is forbidden", func(r map[string]any) {
			p := r["description"].(map[string]any)
			p["compute_ph"] = map[string]any{"skipped": true, "reason": "no_state"}
			r["end_status"] = "uninit"
		}, "jetton_compute_failed", nil},
		{"fake service notifications", func(r map[string]any) { withBody(r, cell.BeginCell().MustStoreUInt(0x7362d09c, 32).EndCell()) }, "unsupported_jetton_opcode", nil},
		{"excess service", func(r map[string]any) { withBody(r, cell.BeginCell().MustStoreUInt(0xd53276db, 32).EndCell()) }, "unsupported_jetton_opcode", nil},
		{"ref with extra trailing bit", func(r map[string]any) { withBody(r, incomingJetton(j.owner, testMemo, true, 0, true)) }, "invalid_jetton_forward_payload", nil},
		{"wrong workchain sender", func(r map[string]any) { r["in_msg"].(map[string]any)["source"] = "-1:" + strings.Repeat("c3", 32) }, "invalid_jetton_sender_wallet", nil},
		{"wrong asset code", func(r map[string]any) { r["account_state_after"] = map[string]any{"code_hash": hashString(99)} }, "jetton_code_mismatch", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := jettonRow(j.wallet, j.code, incomingJetton(j.owner, "48273160", true, 1, false), true)
			tc.alter(row)
			addr := j.wallet
			if row["account"] == j.owner.Raw() {
				addr = j.owner
			}
			raw, _ := json.Marshal(row)
			tx, e := decodeTransaction(raw, addr, fallbackBound())
			if e != nil {
				t.Fatal(e)
			}
			obs, e := DecodeUSDT(tx, proof)
			if !errors.Is(e, tc.err) || obs.Review != tc.want {
				t.Fatal(e, obs.Review)
			}
			positive := tc.want == "" && tc.err == nil
			if positive != obs.Eligible() {
				t.Fatal("unexpected eligibility", e, obs)
			}
			if positive && fmt.Sprintf("%s/%s/%s", obs.ForwardTONRaw, obs.RawAmount, obs.Memo) != "1/9876543/48273160" {
				t.Fatal(obs)
			}
		})
	}
}

func TestUSDTLibraryCodeReferenceBindsOnlyItsProgram(t *testing.T) {
	program := cell.BeginCell().MustStoreUInt(0x1345, 16).EndCell()
	library, e := cell.BeginCell().MustStoreUInt(2, 8).MustStoreSlice(program.Hash(), 256).EndCellSpecial(true)
	if e != nil {
		t.Fatal(e)
	}
	restored, e := getterBOC(base64.StdEncoding.EncodeToString(library.ToBOC()), 1024, 8)
	if e != nil || !sameProgram(restored, program) {
		t.Fatal("authentic library reference didn't bind code", e)
	}
	different := cell.BeginCell().MustStoreUInt(0x1346, 16).EndCell()
	if sameProgram(restored, different) {
		t.Fatal("library reference accepted another program")
	}
}
