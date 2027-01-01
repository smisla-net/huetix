package tonpilot

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/xssnick/tonutils-go/tvm/cell"
)

type observedHistory struct {
	Transactions []struct {
		Account, Hash, LT, Finality string
		PrevHash                    string `json:"prev_trans_hash"`
		PrevLT                      string `json:"prev_trans_lt"`
		Orig                        string `json:"orig_status"`
		End                         string `json:"end_status"`
		MC                          int    `json:"mc_block_seqno"`
		Now                         int64
		Emulated                    *bool
		Out                         []any `json:"out_msgs"`
		Description                 map[string]json.RawMessage
		Before                      map[string]string `json:"account_state_before"`
		In                          *struct {
			Source, Destination, Value string
			Bounce, Bounced            *bool
			Content                    struct{ Body, Hash string } `json:"message_content"`
		} `json:"in_msg"`
	}
}

func TestFinalizedWireAndExactHistoryBounds(t *testing.T) {
	h := NewHistory()
	server := httptest.NewTLSServer(h)
	defer server.Close()
	get := func(path string, status int, target any) http.Header {
		t.Helper()
		res, err := server.Client().Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != status {
			t.Fatalf("%s: HTTP %d, want %d", path, res.StatusCode, status)
		}
		if target == nil {
			_, _ = io.Copy(io.Discard, res.Body)
			return res.Header
		}
		if err := json.NewDecoder(res.Body).Decode(target); err != nil {
			t.Fatal(err)
		}
		return res.Header
	}
	txPath := func(account, filters string) string {
		return "/api/v3/transactions?sort=desc&limit=20&account=" + url.QueryEscape(account) + filters
	}
	var empty observedHistory
	get(txPath(EmptyOwner, ""), 200, &empty)
	if empty.Transactions == nil || len(empty.Transactions) != 0 {
		t.Fatalf("new account was not explicit empty history: %+v", empty)
	}

	older := h.Append(Input{Account: ActiveOwner, Variant: Service})
	memo := "84351267"
	stamp := time.Unix(1796300000, 0).UTC()
	latest := h.Append(Input{Account: ActiveOwner, Variant: Active, Memo: memo, Value: "12345678901", SnakeAt: 8, At: stamp})
	get(txPath(ActiveOwner, ""), 200, &empty)
	if len(empty.Transactions) != 2 {
		t.Fatalf("expected two account transactions: %+v", empty)
	}
	r := empty.Transactions[0]
	if r.LT != stringLT(latest.LT) || latest.LT <= 1<<53 || r.PrevLT != stringLT(older.LT) ||
		r.Hash != latest.Hash || r.PrevHash != older.Hash || r.Finality != "finalized" || r.Emulated == nil || *r.Emulated ||
		r.Account != ActiveOwner || r.MC != latest.MC || r.Now != stamp.Unix() || r.Before["code_hash"] != walletCode() ||
		r.Out == nil || len(r.Out) != 0 || r.In == nil || r.In.Value != "12345678901" || r.In.Source != Sender || r.In.Destination != ActiveOwner {
		t.Fatalf("wrong pinned history: %+v", r)
	}
	boc, err := base64.StdEncoding.DecodeString(r.In.Content.Body)
	if err != nil {
		t.Fatal(err)
	}
	body, err := cell.FromBOC(boc)
	if err != nil {
		t.Fatal(err)
	}
	slice := body.MustBeginParse()
	if slice.MustLoadUInt(32) != 0 || base64.StdEncoding.EncodeToString(body.Hash()) != r.In.Content.Hash {
		t.Fatal("body is not the published op0 cell")
	}
	decoded, err := slice.LoadStringSnake()
	if err != nil || decoded != memo {
		t.Fatalf("Snake memo changed: %q %v", decoded, err)
	}

	get(txPath(ActiveOwner, "&end_lt="+r.PrevLT), 200, &empty)
	if len(empty.Transactions) != 1 || empty.Transactions[0].Hash != older.Hash {
		t.Fatal("inclusive predecessor not returned")
	}
	get(txPath(ActiveOwner, "&lt="+r.PrevLT+"&hash="+url.QueryEscape(older.Hash)), 200, &empty)
	if len(empty.Transactions) != 1 || empty.Transactions[0].Hash != older.Hash {
		t.Fatal("exact hash/LT not returned")
	}
	get(txPath(ActiveOwner, "&lt="+r.PrevLT+"&hash="+url.QueryEscape(latest.Hash)), 200, &empty)
	if len(empty.Transactions) != 0 {
		t.Fatal("mismatched exact hash was not empty")
	}
	get(txPath(ActiveOwner, "&offset=20"), 400, nil)

	h.Hide(ActiveOwner, older.LT, true)
	get(txPath(ActiveOwner, ""), 200, &empty)
	if len(empty.Transactions) != 1 || empty.Transactions[0].PrevLT != r.PrevLT {
		t.Fatal("gap fixture silently rewrote the successor")
	}

	h.Fault(ActiveOwner, 429, "7")
	if get(txPath(ActiveOwner, ""), 429, nil).Get("Retry-After") != "7" {
		t.Fatal("lost quota header")
	}
	get(txPath(EmptyOwner, ""), 200, &empty)
	var mc struct {
		Last struct {
			GlobalID int `json:"global_id"`
			Seqno    int
			GenUtime string `json:"gen_utime"`
		}
	}
	get("/api/v3/masterchainInfo", 200, &mc)
	if mc.Last.GlobalID != -239 || mc.Last.Seqno != latest.MC || mc.Last.GenUtime == "" {
		t.Fatalf("wrong index evidence %+v", mc.Last)
	}
}

func TestUninitCreditAndJettonBOCs(t *testing.T) {
	h := NewHistory()
	for _, variant := range []Variant{Uninitialized, UninitNoGas, UninitBounceable} {
		h.Append(Input{Account: EmptyOwner, Variant: variant, Memo: "19584260"})
	}
	server := httptest.NewTLSServer(h)
	defer server.Close()
	r, err := server.Client().Get(server.URL + "/api/v3/transactions?limit=3&account=" + url.QueryEscape(EmptyOwner))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var observed observedHistory
	if err := json.NewDecoder(r.Body).Decode(&observed); err != nil {
		t.Fatal(err)
	}
	if len(observed.Transactions) != 3 {
		t.Fatal("uninit variants missing")
	}
	for i, row := range observed.Transactions {
		var compute struct {
			Skipped bool
			Reason  string
		}
		if err := json.Unmarshal(row.Description["compute_ph"], &compute); err != nil {
			t.Fatal(err)
		}
		reason, bounce := "no_state", i == 0
		if i == 1 {
			reason = "no_gas"
		}
		wantOrig := "uninit"
		if i == 2 {
			wantOrig = "nonexist"
		}
		if row.Orig != wantOrig || row.End != "uninit" || string(row.Description["aborted"]) != "true" ||
			!compute.Skipped || compute.Reason != reason || row.In.Bounce == nil || *row.In.Bounce != bounce {
			t.Fatalf("fixture incorrectly shaped variant %d: %+v", i, row)
		}
	}
	for _, byRef := range []bool{false, true} {
		memo := "93518726"
		s := JettonBody(big.NewInt(1_000_001), memo, 5, byRef, 9, 0).MustBeginParse()
		if s.MustLoadUInt(32) != 0x178d4519 || s.MustLoadUInt(64) != 9 || s.MustLoadBigCoins().Int64() != 1_000_001 ||
			s.MustLoadAddr().StringRaw() != Sender || s.MustLoadAddr().StringRaw() != Sender || s.MustLoadBigCoins().Sign() != 0 ||
			s.MustLoadBoolBit() != byRef {
			t.Fatal("wrong official transfer payload")
		}
		if byRef {
			s = s.MustLoadRef()
		}
		if s.MustLoadUInt(32) != 0 {
			t.Fatal("wrong jetton comment selector")
		}
		if decoded, err := s.LoadStringSnake(); err != nil || decoded != memo {
			t.Fatalf("lost jetton Snake body: %q %v", decoded, err)
		}
	}
}

func TestMutableFinalizedBodyFaultLeavesLTIdentity(t *testing.T) {
	f := NewHistory()
	ref := f.Append(Input{Account: ActiveOwner, Variant: Active, Memo: "61235400", MissingBodyHash: true})
	rec := httptest.NewRecorder()
	get := func() observedHistory {
		t.Helper()
		rec = httptest.NewRecorder()
		f.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v3/transactions?limit=1&account="+url.QueryEscape(ActiveOwner), nil))
		var out observedHistory
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Transactions) != 1 {
			t.Fatal("could not read fixture head")
		}
		return out
	}
	before := get().Transactions[0]
	if before.In.Content.Hash != "" {
		t.Fatal("the incomplete body was published with a hash")
	}
	if !f.ReplaceMemo(ActiveOwner, ref, "61358667", true) {
		t.Fatal("failed to publish a deterministic well-formed contradiction")
	}
	after := get().Transactions[0]
	if after.Hash != before.Hash || after.LT != before.LT || after.Finality != "finalized" || after.In.Content.Hash == "" || after.In.Content.Body == before.In.Content.Body {
		t.Fatal("fault must preserve exact transaction identity while changing verified body content")
	}
}

func TestExplicitEmptyAccountProofPinsExactMasterchain(t *testing.T) {
	f := NewHistory()
	rr := httptest.NewRecorder()
	f.ServeHTTP(rr, httptest.NewRequest("GET", "/api/v2/getAddressInformation?address="+url.QueryEscape(EmptyOwner)+"&seqno=90000000", nil))
	var e struct {
		OK     bool
		Result struct {
			State, Code, Data string
			Balance           json.RawMessage
			Block             struct {
				Seqno, Workchain int
				Root             string `json:"root_hash"`
			} `json:"block_id"`
			Last struct{ LT, Hash string } `json:"last_transaction_id"`
		}
	}
	if rr.Code != 200 || json.Unmarshal(rr.Body.Bytes(), &e) != nil || !e.OK || e.Result.State != "uninitialized" ||
		e.Result.Code != "" || e.Result.Data != "" || string(e.Result.Balance) != "0" || e.Result.Last.LT != "0" ||
		e.Result.Block.Workchain != -1 || e.Result.Block.Seqno != 90000000 || e.Result.Block.Root != digest("master root:", 90000000) {
		t.Fatalf("pinned empty proof incorrect: HTTP %d", rr.Code)
	}
	rr = httptest.NewRecorder()
	f.ServeHTTP(rr, httptest.NewRequest("GET", "/api/v2/getAddressInformation?address="+url.QueryEscape(EmptyOwner), nil))
	if rr.Code != 400 {
		t.Fatal("unbounded latest proof must fail")
	}
}
