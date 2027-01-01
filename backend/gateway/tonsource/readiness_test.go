package tonsource

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestCanonicalBodyRootBindsSameAccountTransactionToExactMemo(t *testing.T) {
	a := fixtureAddress(t)
	row := rowFor(a, headLT, 9, 0, 0, false)
	msg := row["in_msg"].(map[string]any)
	original := msg["message_content"].(map[string]any)["hash"]
	delete(msg["message_content"].(map[string]any), "hash")
	parse := func() (Transaction, error) {
		raw, _ := json.Marshal(row)
		return decodeTransaction(raw, a, fallbackBound())
	}
	first, e := parse()
	if e != nil {
		t.Fatal(e)
	}
	rootA, e := CanonicalNativeBodyHash(first)
	obsA, nativeErr := DecodeNative(first, a, false)
	if e != nil || nativeErr != nil || rootA == [32]byte{} || rootA != first.Inbound.BodyHash || rootA != obsA.BodyRoot || !obsA.Eligible() {
		t.Fatal(rootA, e, nativeErr, obsA.Review)
	}
	changed := "51728436"
	withBody(row, validBOC(changed, false))
	delete(msg["message_content"].(map[string]any), "hash")
	second, e := parse()
	if e != nil || second.Cursor != first.Cursor || second.Inbound.Hash != first.Inbound.Hash {
		t.Fatal(second.Cursor, e)
	}
	rootB, e := CanonicalNativeBodyHash(second)
	obsB, nativeErr := DecodeNative(second, a, false)
	if e != nil || nativeErr != nil || rootA == rootB || rootB == [32]byte{} || rootB != obsB.BodyRoot || string(obsB.Memo) != changed {
		t.Fatal(rootA, rootB, e, nativeErr, obsB.Review)
	}
	// The same LT/tx/msg identity with newly mutated contents cannot
	// invisibly reuse the original canonical fingerprint.
	msg["message_content"].(map[string]any)["hash"] = original
	if _, e := parse(); !errors.Is(e, ErrWire) {
		t.Fatal("wire reused old advertised hash for changed body", e)
	}
}

func stateV2() map[string]any {
	return map[string]any{"ok": true, "result": map[string]any{
		"@type": "raw.fullAccountState", "state": "uninitialized", "balance": "0", "code": "", "data": "", "frozen_hash": "",
		"last_transaction_id": map[string]any{"@type": "internal.transactionId", "lt": "0", "hash": hashString(0)},
		"block_id":            map[string]any{"@type": "ton.blockIdExt", "workchain": -1, "shard": "-9223372036854775808", "seqno": 322, "root_hash": hashString(100), "file_hash": hashString(101)},
	}}
}
func TestV2EmptyReadinessUsesExactTrustedV3MasterchainIdentity(t *testing.T) {
	a := fixtureAddress(t)
	ctx := context.Background()
	for _, scenario := range []struct {
		name   string
		change func(map[string]any)
		ready  bool
		err    error
	}{
		{"true virgin uninitialized", func(v map[string]any) {}, true, nil},
		{"upstream zero balance numeric", func(v map[string]any) { v["balance"] = 0 }, true, nil},
		{"state has code", func(v map[string]any) { v["code"] = "AA==" }, false, nil},
		{"explicit suspension", func(v map[string]any) { v["suspended"] = true }, false, nil},
		{"uninitialized with old tx", func(v map[string]any) {
			v["last_transaction_id"].(map[string]any)["lt"] = "1"
			v["last_transaction_id"].(map[string]any)["hash"] = hashString(40)
		}, false, nil},
		{"active account", func(v map[string]any) { v["state"] = "active" }, false, nil},
		{"frozen account", func(v map[string]any) { v["state"] = "frozen" }, false, nil},
		{"omitted code is incomplete", func(v map[string]any) { delete(v, "code") }, false, ErrWire},
		{"never infer block latest", func(v map[string]any) { v["block_id"].(map[string]any)["seqno"] = 323 }, false, ErrUnfinalized},
		{"v2 hex shard is not pinned decimal", func(v map[string]any) { v["block_id"].(map[string]any)["shard"] = "8000000000000000" }, false, ErrUnfinalized},
		{"same seq but different root", func(v map[string]any) { v["block_id"].(map[string]any)["root_hash"] = hashString(90) }, false, ErrUnfinalized},
		{"v3-known file hash different", func(v map[string]any) { v["block_id"].(map[string]any)["file_hash"] = hashString(91) }, false, ErrUnfinalized},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			calls := 0
			c := fixture(t, "", 2, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v3/masterchainInfo":
					boundary := wireBoundary()
					boundary["last"].(map[string]any)["file_hash"] = hashString(101)
					_ = json.NewEncoder(w).Encode(boundary)
				case "/api/v2/getAddressInformation":
					calls++
					if r.Method != http.MethodGet || r.URL.Query().Get("address") != a.Raw() || r.URL.Query().Get("seqno") != "322" {
						t.Errorf("wrong trusted account query %s %v", r.Method, r.URL.Query())
					}
					response := stateV2()
					scenario.change(response["result"].(map[string]any))
					_ = json.NewEncoder(w).Encode(response)
				default:
					t.Error(r.URL.Path)
					w.WriteHeader(404)
				}
			})
			b, e := c.Boundary(ctx)
			if e != nil || b.FileHash != digest(101) {
				t.Fatal(b, e)
			}
			got, e := c.VerifyUninitialized(ctx, a, b)
			if got != scenario.ready || !errors.Is(e, scenario.err) || calls != 1 {
				t.Fatal(got, e, calls)
			}
			b.MCSeqno++
			got, e = c.VerifyUninitialized(ctx, a, b)
			if got || !errors.Is(e, ErrConfig) || calls != 1 {
				t.Fatal("mutated proof's block accepted", got, e, calls)
			}
		})
	}
}

func TestReadinessUsesBoundAfterStateNotBeforeWalletHint(t *testing.T) {
	a := fixtureAddress(t)
	for _, c := range []struct {
		active  bool
		unsafe  bool
		allowed bool
	}{
		{true, false, true}, {false, false, true}, {true, true, false}, {false, true, false},
	} {
		row := rowFor(a, headLT, 9, 0, 0, c.active)
		if c.unsafe {
			row["account_state_after"] = map[string]any{"code_hash": hashString(97)}
		}
		raw, _ := json.Marshal(row)
		tx, e := decodeTransaction(raw, a, fallbackBound())
		if e != nil || tx.SupportsOwnerAfterState() != c.allowed {
			t.Fatal(c, e)
		}
	}
}

func TestStockV2RefusesContradictoryAccountAndGetterEnvelopes(t *testing.T) {
	addr := fixtureAddress(t)
	for _, tc := range []struct {
		name string
		edit func(map[string]any)
		want error
	}{
		{"bare_success", func(_ map[string]any) {}, nil},
		{"explicit_null", func(r map[string]any) { r["error"] = nil }, nil},
		{"contradictory_string", func(r map[string]any) { r["error"] = "unavailable" }, ErrWire},
		{"contradictory_object", func(r map[string]any) { r["error"] = map[string]any{"code": 503} }, ErrWire},
		{"explicit_refusal", func(r map[string]any) { r["ok"], r["error"] = false, "unavailable" }, ErrUnavailable},
		{"missing_status", func(r map[string]any) { delete(r, "ok") }, ErrWire},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			wallet, err := ParseAddress("0:" + strings.Repeat("b2", 32))
			if err != nil {
				t.Fatal(err)
			}
			c, err := NewClient(Config{Endpoint: "https://stock-v2.example.test/api/v3"})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(c.Close)
			c.now = func() time.Time { return fixtureClock }
			var boundaryReads, accountReads, getterReads int
			c.http.Transport = authTestTransport(func(req *http.Request) (*http.Response, error) {
				var reply map[string]any
				switch req.URL.Path {
				case "/api/v3/masterchainInfo":
					boundaryReads++
					reply = wireBoundary()
					reply["last"].(map[string]any)["file_hash"] = hashString(101)
				case "/api/v2/getAddressInformation":
					if req.Method != http.MethodGet || req.URL.Query().Get("address") != addr.Raw() || req.URL.Query().Get("seqno") != "322" {
						t.Fatal("wrong stock v2 state request")
					}
					accountReads++
					reply = stateV2()
					tc.edit(reply)
				case "/api/v2/runGetMethod":
					var received struct {
						Address, Method string
						Seqno           int
					}
					if err := json.NewDecoder(req.Body).Decode(&received); err != nil ||
						req.Method != http.MethodPost || received.Address != usdtMasterAddress().Raw() ||
						received.Method != "get_wallet_address" || received.Seqno != 322 {
						t.Fatal("wrong stock v2 getter request", err)
					}
					getterReads++
					result := stateV2()["result"].(map[string]any)
					reply = map[string]any{"ok": true, "result": map[string]any{
						"@type": "smc.runResult", "exit_code": 0, "block_id": result["block_id"],
						"last_transaction_id": map[string]any{"@type": "internal.transactionId", "lt": "1", "hash": hashString(10)},
						"stack":               []any{stackCell(addrCell(wallet))},
					}}
					tc.edit(reply)
				default:
					t.Fatal("unexpected TON wire request", req.URL.Path)
				}
				raw, err := json.Marshal(reply)
				if err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(raw))),
					Header: http.Header{"Content-Type": {"application/json"}}}, nil
			})
			b, err := c.Boundary(ctx)
			if err != nil {
				t.Fatal(err)
			}
			ok, stateErr := c.VerifyUninitialized(ctx, addr, b)
			if !errors.Is(stateErr, tc.want) || ok != (tc.want == nil) {
				t.Errorf("account authority=%t err=%v want err=%v", ok, stateErr, tc.want)
			}
			got, getterErr := c.ResolveUSDTWallet(ctx, addr, b)
			if !errors.Is(getterErr, tc.want) ||
				(tc.want == nil && got.Wallet != wallet) || (tc.want != nil && got != (JettonBinding{})) {
				t.Errorf("getter authority=%t err=%v want err=%v", got.Wallet == wallet, getterErr, tc.want)
			}
			if boundaryReads != 1 || accountReads != 1 || getterReads != 1 {
				t.Fatalf("wire request counts boundary/account/getter=%d/%d/%d", boundaryReads, accountReads, getterReads)
			}
		})
	}
}
