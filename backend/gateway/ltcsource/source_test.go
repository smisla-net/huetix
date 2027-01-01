package ltcsource

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
	"github.com/smisla-net/huetix/backend/gateway/btcsource"
)

func TestLitecoinMainnetMWEBOnlyCountsOrdinaryOutputs(t *testing.T) {
	fixture, hash := makeFixtureBlock(t, mainnetMWEB, true)
	profile := chainProfile{NetworkLitecoin, "main", LitecoinGenesis}
	body, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	got, err := parseBlock(context.Background(), body, mainnetMWEB, hash, profile)
	if err != nil || len(got.Outputs) != 1 {
		t.Fatalf("decode MWEB block: %+v, %v", got, err)
	}
	want := fixture["tx"].([]map[string]any)[1]["txid"]
	if out := got.Outputs[0]; out.Outpoint.TxID != want || out.Outpoint.Network != NetworkLitecoin ||
		out.Outpoint.Vout != 1 || out.Satoshis != 501 || out.TxPosition != 1 || out.Coinbase {
		t.Fatalf("wrong payment fact: %+v", out)
	}

	cases := map[string]func(map[string]any){
		"missing extension":          func(block map[string]any) { delete(block, "mweb") },
		"wrong extension commitment": func(block map[string]any) { block["mweb"].(map[string]any)["hash"] = strings.Repeat("ab", 32) },
		"bad tx count":               func(block map[string]any) { block["nTx"] = 2 },
		"wrong header":               func(block map[string]any) { block["nonce"] = 999 },
		"wrong transaction order": func(block map[string]any) {
			txs := block["tx"].([]any)
			txs[1], txs[2] = txs[2], txs[1]
		},
		"substituted amount":        func(block map[string]any) { outputRow(block)["value"] = 0.12345678 },
		"extension output metadata": func(block map[string]any) { outputRow(block)["ismweb"] = true },
		"missing HogEx flag": func(block map[string]any) {
			tx := block["tx"].([]any)[2].(map[string]any)
			h := tx["hex"].(string)
			tx["hex"] = h[:10] + "01" + h[12:]
		},
		"unknown extension after valid payment": func(block map[string]any) {
			tx := block["tx"].([]any)[2].(map[string]any)
			h := tx["hex"].(string)
			tx["hex"] = h[:len(h)-10] + "01" + h[len(h)-8:]
		},
	}
	for label, mutate := range cases {
		t.Run(label, func(t *testing.T) {
			var copy map[string]any
			if err := json.Unmarshal(body, &copy); err != nil {
				t.Fatal(err)
			}
			mutate(copy)
			raw, err := json.Marshal(copy)
			if err != nil {
				t.Fatal(err)
			}
			b, err := parseBlock(context.Background(), raw, mainnetMWEB, hash, profile)
			if !errors.Is(err, ErrInvalid) || b.Hash != "" || len(b.Outputs) != 0 {
				t.Fatalf("expected closed block read, got %+v %v", b, err)
			}
		})
	}
}

func outputRow(block map[string]any) map[string]any {
	return block["tx"].([]any)[1].(map[string]any)["vout"].([]any)[1].(map[string]any)
}

func TestLitecoinCoreLegacyRPCAndReorg(t *testing.T) {
	fixture, hash := makeFixtureBlock(t, 2, false)
	parent := fixture["previousblockhash"].(string)
	var change atomic.Bool
	var hashes atomic.Int32
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, auth := r.BasicAuth()
		var req struct {
			Method  string
			Params  []json.RawMessage
			ID      int
			JSONRPC *string
		}
		if !auth || user != "reader" || password != "fixture" || r.Method != http.MethodPost ||
			r.URL.Path != "/" || json.NewDecoder(r.Body).Decode(&req) != nil || req.ID != 1 || req.JSONRPC != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var response any
		switch req.Method {
		case "getblockchaininfo":
			response = map[string]any{"chain": "regtest", "blocks": 2, "headers": 2, "bestblockhash": hash,
				"pruned": false, "initialblockdownload": false}
		case "getblockhash":
			if len(req.Params) != 1 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch string(req.Params[0]) {
			case "0":
				response = RegtestGenesis
			case "1":
				response = parent
			case "2":
				response = hash
				if change.Load() && hashes.Add(1) > 1 {
					response = strings.Repeat("ab", 32)
				}
			}
		case "getblock":
			if len(req.Params) == 2 && string(req.Params[0]) == fmt.Sprintf("%q", hash) && string(req.Params[1]) == "2" {
				response = fixture
			}
		}
		if response == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "result": response, "error": nil})
	}))
	defer node.Close()
	cfg := btcsource.ClientConfig{Endpoint: node.URL, Username: "reader", Password: "fixture"}
	client, err := NewRegtest(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	ctx := context.Background()
	pos, err := client.Position(ctx)
	if err != nil || pos.Network != NetworkRegtest || pos.TipHeight != 2 || pos.TipHash != hash {
		t.Fatalf("position: %+v, %v", pos, err)
	}
	block, err := client.ReadBlock(ctx, 2)
	if err != nil || block.ParentHash != parent || len(block.Outputs) != 1 || block.Outputs[0].Outpoint.Network != NetworkRegtest {
		t.Fatalf("read block: %+v, %v", block, err)
	}
	gotHash, err := client.HashAt(ctx, 1)
	if err != nil || gotHash != parent {
		t.Fatalf("hash: %s, %v", gotHash, err)
	}
	main, err := NewLitecoin(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer main.CloseIdleConnections()
	if _, err := main.Position(ctx); !errors.Is(err, ErrWrongChain) {
		t.Fatalf("accepted regtest from mainnet adapter: %v", err)
	}
	change.Store(true)
	if stale, err := client.ReadBlock(ctx, 2); !errors.Is(err, ErrChainChanged) || stale.Hash != "" {
		t.Fatalf("reorg read escaped with evidence: %+v %v", stale, err)
	}
}

func TestLitecoinCoreRefusesInsecureEndpoint(t *testing.T) {
	for _, endpoint := range []string{"http://merchant.example.invalid:9332", "https://foo:secret@merchant.example.invalid",
		"http://127.0.0.1:9332/wallet/demo", "https://merchant.example.invalid/?key=value", "http://127.0.0.1"} {
		if _, err := NewLitecoin(btcsource.ClientConfig{Endpoint: endpoint}); !errors.Is(err, ErrConfig) {
			t.Errorf("unsupported endpoint passed validation: %s", endpoint)
		}
	}
	if _, err := NewRegtest(btcsource.ClientConfig{Endpoint: "https://127.0.0.1:19332"}); !errors.Is(err, ErrConfig) {
		t.Errorf("regtest accepted remote configuration: %v", err)
	}
}

func makeFixtureBlock(t *testing.T, height uint32, mweb bool) (map[string]any, string) {
	t.Helper()
	var parent chainhash.Hash
	parent[0] = 7
	program := append([]byte{0, 20}, bytes.Repeat([]byte{0x73}, 20)...)
	coinbase := wire.NewMsgTx(2)
	coinbase.AddTxIn(wire.NewTxIn(&wire.OutPoint{Index: ^uint32(0)}, []byte{0x55, 0x01}, nil))
	coinbase.AddTxOut(wire.NewTxOut(500, program))

	payment := wire.NewMsgTx(2)
	payment.AddTxIn(wire.NewTxIn(&wire.OutPoint{Hash: parent, Index: 3}, nil, wire.TxWitness{[]byte{0x51}}))
	payment.AddTxOut(wire.NewTxOut(999, []byte{0x51}))
	payment.AddTxOut(wire.NewTxOut(501, program))
	block := map[string]any{"height": height, "confirmations": 1, "previousblockhash": parent.String(), "version": 2,
		"bits": "1e0ffff0", "nonce": 2, "time": 1234567890}
	txs := []map[string]any{makeFixtureTx(t, coinbase, true, false), makeFixtureTx(t, payment, false, false)}
	hashes := []chainhash.Hash{coinbase.TxHash(), payment.TxHash()}
	if mweb {
		extHash := bytes.Repeat([]byte{0x96}, 32)
		block["mweb"] = map[string]any{"height": height, "hash": hex.EncodeToString(extHash)}
		hogex := wire.NewMsgTx(2)
		// The first extension block may have a HogEx with zero inputs.
		hogex.AddTxOut(wire.NewTxOut(0, append([]byte{0x58, 0x20}, extHash...)))
		hogex.AddTxOut(wire.NewTxOut(500, program))
		txs = append(txs, makeFixtureTx(t, hogex, false, true))
		hashes = append(hashes, hogex.TxHash())
	}
	header := wire.BlockHeader{Version: 2, PrevBlock: parent, MerkleRoot: merkleRoot(hashes),
		Timestamp: time.Unix(1234567890, 0), Bits: 0x1e0ffff0, Nonce: 2}
	id := header.BlockHash().String()
	block["hash"], block["merkleroot"], block["nTx"], block["tx"] = id, header.MerkleRoot.String(), len(txs), txs
	return block, id
}

func makeFixtureTx(t *testing.T, tx *wire.MsgTx, coinbase, hogex bool) map[string]any {
	t.Helper()
	var bytes bytes.Buffer
	if err := tx.Serialize(&bytes); err != nil {
		t.Fatal(err)
	}
	raw := bytes.Bytes()
	if hogex {
		out := append(append([]byte{}, raw[:4]...), 0, 8)
		out = append(out, raw[4:len(raw)-4]...)
		out = append(out, 0)
		raw = append(out, raw[len(raw)-4:]...)
	}
	ins := make([]any, 0, len(tx.TxIn))
	for _, input := range tx.TxIn {
		row := map[string]any{"ismweb": false}
		if coinbase {
			row["coinbase"] = hex.EncodeToString(input.SignatureScript)
		} else {
			row["txid"], row["vout"] = input.PreviousOutPoint.Hash.String(), input.PreviousOutPoint.Index
		}
		ins = append(ins, row)
	}
	outs := make([]any, 0, len(tx.TxOut))
	for i, output := range tx.TxOut {
		outs = append(outs, map[string]any{"ismweb": false, "n": i,
			"value":        json.Number(fmt.Sprintf("%d.%08d", output.Value/100000000, output.Value%100000000)),
			"scriptPubKey": map[string]any{"hex": hex.EncodeToString(output.PkScript)}})
	}
	return map[string]any{"txid": tx.TxHash().String(), "hex": hex.EncodeToString(raw), "vin": ins, "vout": outs}
}

type headerTimeoutTransport struct{}

func (headerTimeoutTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, context.DeadlineExceeded
}

func TestHeaderTimeoutBeforeContextDeadline(t *testing.T) {
	c, err := NewRegtest(btcsource.ClientConfig{Endpoint: "http://127.0.0.1:18443", Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport = headerTimeoutTransport{}
	// A provider URL or the underlying HTTP error must never escape.
	if pos, err := c.Position(t.Context()); pos.Network != "" || err != context.DeadlineExceeded {
		t.Fatalf("expected a clean deadline without a position, got %v", err)
	}
}
