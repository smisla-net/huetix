package btcsource

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	testBlockHash   = strings.Repeat("1", 64)
	testParentHash  = strings.Repeat("2", 64)
	testTxID        = strings.Repeat("3", 64)
	testWitnessHash = strings.Repeat("4", 64)
	testCoinbaseID  = strings.Repeat("5", 64)
	testInputTxID   = strings.Repeat("6", 64)
	testOtherHash   = strings.Repeat("7", 64)
	testScriptA     = "0014" + strings.Repeat("a", 40)
	testScriptB     = "0014" + strings.Repeat("b", 40)
)

func syntheticCoreBlock() string {
	return fmt.Sprintf(`{"hash":"%s","height":5,"previousblockhash":"%s","time":1234567890,"confirmations":2,"nTx":2,
"tx":[{"txid":"%s","vin":[{"coinbase":"0101"}],"vout":[{"value":50.00000000,"n":0,"scriptPubKey":{"hex":"51"}}]},
{"txid":"%s","hash":"%s","vin":[{"txid":"%s","vout":1}],"vout":[
{"value":0.00000011,"n":0,"scriptPubKey":{"hex":"%s","address":"untrusted ignored address hint"}},
{"value":0.00000011,"n":1,"scriptPubKey":{"hex":"%s","address":"wrong ignored alias"}},
{"value":0,"n":2,"scriptPubKey":{"hex":""}}]}]}`,
		testBlockHash, testParentHash, testCoinbaseID, testTxID, testWitnessHash, testInputTxID, testScriptA, testScriptB)
}

type coreDouble struct {
	fixture         string
	genesis         string
	parent          string
	chain           string
	pruned          bool
	forkAfter       bool
	body            string
	httpStatus      int
	chunkedOversize bool
	seenMu          sync.Mutex
	seen            []string
	countFive       int
}

func normalCoreDouble() *coreDouble {
	return &coreDouble{fixture: syntheticCoreBlock(), genesis: RegtestGenesis, parent: testParentHash, chain: "regtest"}
}

func openDouble(t *testing.T, d *coreDouble, limit int64) *Client {
	t.Helper()
	s := httptest.NewServer(d.handler(t))
	t.Cleanup(s.Close)
	c, err := NewRegtest(ClientConfig{Endpoint: s.URL, Username: "read", Password: "synthetic:not-a-credential", ResponseLimit: limit})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.CloseIdleConnections)
	return c
}

func (d *coreDouble) handler(t *testing.T) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.seenMu.Lock()
		defer d.seenMu.Unlock()
		user, pass, ok := r.BasicAuth()
		if !ok || user != "read" || pass != "synthetic:not-a-credential" || r.Method != "POST" || r.URL.String() != "/" {
			t.Error("wrong private transport scope")
			w.WriteHeader(403)
			return
		}
		var q struct {
			Version string `json:"jsonrpc"`
			ID      int
			Method  string
			Params  []json.RawMessage
		}
		if json.NewDecoder(r.Body).Decode(&q) != nil || q.Version != "2.0" || q.ID != 1 || q.Params == nil {
			t.Error("wrong request envelope")
			w.WriteHeader(400)
			return
		}
		d.seen = append(d.seen, q.Method)
		if d.httpStatus != 0 {
			if d.httpStatus == 302 {
				w.Header().Set("Location", "/wrong")
			}
			w.WriteHeader(d.httpStatus)
			return
		}
		if d.chunkedOversize {
			w.(http.Flusher).Flush()
			_, _ = io.WriteString(w, strings.Repeat("x", 4097))
			return
		}
		if d.body != "" {
			if len(d.body) > 4096 {
				w.Header().Set("Content-Length", fmt.Sprint(len(d.body)))
			}
			_, _ = io.WriteString(w, d.body)
			return
		}
		var result string
		switch q.Method {
		case "getblockhash":
			if len(q.Params) != 1 {
				t.Error("invalid height request")
				w.WriteHeader(400)
				return
			}
			switch string(q.Params[0]) {
			case "0":
				result = fmt.Sprintf("%q", d.genesis)
			case "4":
				result = fmt.Sprintf("%q", d.parent)
			case "5":
				d.countFive++
				hash := testBlockHash
				if d.forkAfter && d.countFive > 1 {
					hash = testOtherHash
				}
				result = fmt.Sprintf("%q", hash)
			default:
				t.Error("unexpected height")
				w.WriteHeader(400)
				return
			}
		case "getblock":
			if len(q.Params) != 2 || string(q.Params[0]) != fmt.Sprintf("%q", testBlockHash) || string(q.Params[1]) != "2" {
				t.Error("invalid block request")
				w.WriteHeader(400)
				return
			}
			result = d.fixture
		case "getblockchaininfo":
			if len(q.Params) != 0 {
				t.Error("unexpected chain parameters")
				w.WriteHeader(400)
				return
			}
			result = fmt.Sprintf(`{"chain":"%s","blocks":5,"headers":7,"bestblockhash":"%s","initialblockdownload":true,"pruned":%t`, d.chain, testBlockHash, d.pruned)
			if d.pruned {
				result += `,"pruneheight":4`
			}
			result += "}"
		default:
			t.Error("unexpected RPC")
			w.WriteHeader(400)
			return
		}
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":%s}`, result)
	})
}

func TestBitcoinMainnetVerifiedHTTPSAndOutpointIdentity(t *testing.T) {
	d := normalCoreDouble()
	d.genesis, d.chain = BitcoinGenesis, "main"
	s := httptest.NewTLSServer(d.handler(t))
	t.Cleanup(s.Close)
	c, err := NewBitcoin(ClientConfig{Endpoint: s.URL, Username: "read", Password: "synthetic:not-a-credential"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.CloseIdleConnections)
	if hash, err := c.HashAt(t.Context(), 0); hash != "" || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("untrusted TLS certificate accepted: %q, %v", hash, err)
	}
	c.CloseIdleConnections()
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	c.http.Transport.(*http.Transport).TLSClientConfig.RootCAs = roots

	if hash, err := c.HashAt(t.Context(), 0); hash != BitcoinGenesis || err != nil {
		t.Fatalf("unexpected genesis witness: %q, %v", hash, err)
	}
	if hash, err := c.HashAt(t.Context(), 5); hash != testBlockHash || err != nil {
		t.Fatalf("unexpected active hash: %q, %v", hash, err)
	}
	if p, err := c.Position(t.Context()); p.Network != NetworkBitcoin || p.TipHash != testBlockHash || err != nil {
		t.Fatalf("unexpected mainnet snapshot: %+v, %v", p, err)
	}
	block, err := c.ReadBlock(t.Context(), 5)
	if err != nil || block.Network != NetworkBitcoin || len(block.Outputs) != 4 {
		t.Fatalf("unexpected mainnet block: %+v, %v", block, err)
	}
	a, b := block.Outputs[1], block.Outputs[2]
	if a.Outpoint != (Outpoint{NetworkBitcoin, testTxID, 0}) || b.Outpoint != (Outpoint{NetworkBitcoin, testTxID, 1}) ||
		a.Satoshis != 11 || b.Satoshis != 11 || a.ScriptPubKey != testScriptA || b.ScriptPubKey != testScriptB {
		t.Fatal("mainnet outpoints, exact scripts or sats were changed")
	}
}

func TestBitcoinMainnetRefusesRegtestAndRemotePlaintext(t *testing.T) {
	for _, endpoint := range []string{"http://node.example:8332", "http://localhost:8332", "http://192.0.2.1:8332",
		"https://user:secret@node.example", "https://node.example/wallet/a", "https://node.example:0",
		"https://node.example:0443", "https://node.example:", "https://node.example#",
		"https://node.example/?", "https://[fe80::1%25eth0]:8332"} {
		if got, err := NewBitcoin(ClientConfig{Endpoint: endpoint}); got != nil || !errors.Is(err, ErrConfig) {
			t.Fatalf("unsafe mainnet endpoint accepted: %q", endpoint)
		}
	}
	for _, endpoint := range []string{"https://node.example", "https://node.example:8443/", "https://[2001:db8::1]",
		"http://127.0.0.1:8332", "http://[::1]:8332"} {
		if c, err := NewBitcoin(ClientConfig{Endpoint: endpoint}); err != nil || c == nil {
			t.Fatalf("valid mainnet endpoint refused: %q, %v", endpoint, err)
		}
	}
	d := normalCoreDouble()
	s := httptest.NewServer(d.handler(t))
	t.Cleanup(s.Close)
	c, err := NewBitcoin(ClientConfig{Endpoint: s.URL, Username: "read", Password: "synthetic:not-a-credential"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.CloseIdleConnections)
	if h, err := c.HashAt(t.Context(), 5); h != "" || !errors.Is(err, ErrWrongChain) {
		t.Fatalf("regtest hash admitted to mainnet: %q, %v", h, err)
	}
	if p, err := c.Position(t.Context()); p.Network != "" || !errors.Is(err, ErrWrongChain) {
		t.Fatalf("regtest position admitted to mainnet: %+v, %v", p, err)
	}
	if b, err := c.ReadBlock(t.Context(), 5); b.Outputs != nil || !errors.Is(err, ErrWrongChain) {
		t.Fatalf("regtest block admitted to mainnet: %+v, %v", b, err)
	}
}

func TestRegtestReadOnlyWireAndOutpointIdentity(t *testing.T) {
	d := normalCoreDouble()
	d.pruned = true
	c := openDouble(t, d, 0)
	p, err := c.Position(t.Context())
	if err != nil || p != (Position{Network: NetworkRegtest, TipHeight: 5, HeaderHeight: 7, TipHash: testBlockHash, InitialDownload: true, Pruned: true, PruneHeight: 4}) {
		t.Fatalf("unexpected position: %+v, %v", p, err)
	}
	b, err := c.ReadBlock(t.Context(), 5)
	if err != nil || b.Network != NetworkRegtest || b.Hash != testBlockHash || b.ParentHash != testParentHash ||
		b.Height != 5 || b.Time != 1234567890 || len(b.Outputs) != 4 {
		t.Fatalf("unexpected block facts: %+v, %v", b, err)
	}
	want := []Output{
		{Outpoint{NetworkRegtest, testCoinbaseID, 0}, 0, "51", 50 * satsPerBTC, true},
		{Outpoint{NetworkRegtest, testTxID, 0}, 1, testScriptA, 11, false},
		{Outpoint{NetworkRegtest, testTxID, 1}, 1, testScriptB, 11, false},
		{Outpoint{NetworkRegtest, testTxID, 2}, 1, "", 0, false},
	}
	if !slices.Equal(b.Outputs, want) {
		t.Fatal("outpoints, exact scripts or sats were changed")
	}
	d.seenMu.Lock()
	defer d.seenMu.Unlock()
	if !slices.Equal(d.seen, []string{"getblockhash", "getblockchaininfo", "getblockhash", "getblockhash", "getblockhash", "getblock", "getblockhash", "getblockhash"}) {
		t.Fatalf("unexpected read commands: %v", d.seen)
	}
}

func TestRegtestFailClosedBlockEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		modify func(*coreDouble)
		want   error
	}{
		{"wrong genesis", func(d *coreDouble) { d.genesis = testOtherHash }, ErrWrongChain},
		{"wrong parent", func(d *coreDouble) { d.parent = testOtherHash }, ErrChainChanged},
		{"height no longer active", func(d *coreDouble) { d.forkAfter = true }, ErrChainChanged},
		{"isolated block by hash", func(d *coreDouble) {
			d.fixture = strings.Replace(d.fixture, `"confirmations":2`, `"confirmations":-1`, 1)
		}, ErrChainChanged},
		{"wrong hash", func(d *coreDouble) { d.fixture = strings.Replace(d.fixture, testBlockHash, testOtherHash, 1) }, ErrInvalid},
		{"wrong height", func(d *coreDouble) { d.fixture = strings.Replace(d.fixture, `"height":5`, `"height":6`, 1) }, ErrInvalid},
		{"missing transaction", func(d *coreDouble) { d.fixture = strings.Replace(d.fixture, `"nTx":2`, `"nTx":3`, 1) }, ErrInvalid},
		{"repeated txid", func(d *coreDouble) { d.fixture = strings.Replace(d.fixture, testTxID, testCoinbaseID, 1) }, ErrInvalid},
		{"inconsistent vout", func(d *coreDouble) { d.fixture = strings.Replace(d.fixture, `"n":1`, `"n":0`, 1) }, ErrInvalid},
		{"second coinbase", func(d *coreDouble) {
			d.fixture = strings.Replace(d.fixture, fmt.Sprintf(`"txid":"%s","vout":1`, testInputTxID), `"coinbase":"1234"`, 1)
		}, ErrInvalid},
		{"noncanonical script", func(d *coreDouble) {
			d.fixture = strings.Replace(d.fixture, testScriptA, strings.ToUpper(testScriptA), 1)
		}, ErrInvalid},
		{"reported amount is string", func(d *coreDouble) { d.fixture = strings.Replace(d.fixture, `0.00000011`, `"0.00000011"`, 1) }, ErrInvalid},
		{"duplicate money key", func(d *coreDouble) {
			d.fixture = strings.Replace(d.fixture, `"value":0.00000011`, `"Value":1,"value":0.00000011`, 1)
		}, ErrInvalid},
		{"non-ASCII lookalike key", func(d *coreDouble) { d.fixture = strings.Replace(d.fixture, `"scriptPubKey"`, `"ſcriptPubKey"`, 1) }, ErrInvalid},
		{"missing amount", func(d *coreDouble) { d.fixture = strings.Replace(d.fixture, `"value":0.00000011,`, "", 1) }, ErrInvalid},
		{"empty result", func(d *coreDouble) { d.body = `{"jsonrpc":"2.0","id":1,"result":null}` }, ErrInvalid},
		{"wrong result ID", func(d *coreDouble) { d.body = `{"jsonrpc":"2.0","id":2,"result":"no"}` }, ErrInvalid},
		{"source error", func(d *coreDouble) {
			d.body = `{"jsonrpc":"2.0","id":1,"error":{"code":-1,"message":"secret provider body never emitted"}}`
		}, ErrUnavailable},
		{"truncated JSON", func(d *coreDouble) { d.body = `{"jsonrpc":"2.0","id":1,"result":"no"` }, ErrInvalid},
		{"redirect", func(d *coreDouble) { d.httpStatus = 302 }, ErrUnavailable},
		{"throttled", func(d *coreDouble) { d.httpStatus = 429 }, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := normalCoreDouble()
			tc.modify(d)
			block, err := openDouble(t, d, 0).ReadBlock(t.Context(), 5)
			if !errors.Is(err, tc.want) || block.Network != "" || block.Outputs != nil {
				t.Fatalf("invalid source accepted (%v, %v)", block.Network, err)
			}
			if strings.Contains(err.Error(), "secret provider body") {
				t.Fatal("RPC body leaked")
			}
			if tc.name == "redirect" {
				d.seenMu.Lock()
				defer d.seenMu.Unlock()
				if len(d.seen) != 1 {
					t.Fatal("redirect followed")
				}
			}
		})
	}
}

func TestRegtestSourceAdmissionBodyAndDeadline(t *testing.T) {
	for _, endpoint := range []string{"", "https://127.0.0.1:18443", "http://localhost:18443",
		"http://192.0.2.1:18443", "http://127.0.0.1", "http://127.0.0.1:0", "http://127.0.0.1:018443",
		"http://127.0.0.1:18443/wallet/name", "http://127.0.0.1:18443/?", "http://127.0.0.1:18443#",
		"http://user:secret@127.0.0.1:18443", "http://127.0.0.1:18443/%2f", "http://[::ffff:127.0.0.1]:18443"} {
		p, err := NewRegtest(ClientConfig{Endpoint: endpoint})
		if p != nil || !errors.Is(err, ErrConfig) {
			t.Fatalf("unexpected endpoint acceptance: %q", endpoint)
		}
	}
	for _, cfg := range []ClientConfig{
		{Endpoint: "http://127.0.0.1:18443", Username: "u"},
		{Endpoint: "http://127.0.0.1:18443", Username: "u:x", Password: "p"},
		{Endpoint: "http://127.0.0.1:18443", ResponseLimit: maxResponse + 1},
		{Endpoint: "http://127.0.0.1:18443", Timeout: maxTimeout + time.Second},
	} {
		if _, err := NewRegtest(cfg); !errors.Is(err, ErrConfig) {
			t.Fatal("unsafe config accepted")
		}
	}
	t.Run("stream cap", func(t *testing.T) {
		d := normalCoreDouble()
		d.chunkedOversize = true
		if got, e := openDouble(t, d, 4096).ReadBlock(t.Context(), 5); !errors.Is(e, ErrResponseLimit) || got.Outputs != nil {
			t.Fatal("oversize chunked body was accepted")
		}
	})
	t.Run("content length cap", func(t *testing.T) {
		d := normalCoreDouble()
		d.body = strings.Repeat("x", 4097)
		if got, e := openDouble(t, d, 4096).ReadBlock(t.Context(), 5); !errors.Is(e, ErrResponseLimit) || got.Outputs != nil {
			t.Fatal("oversize body was accepted")
		}
	})
	t.Run("chain labels disagree", func(t *testing.T) {
		d := normalCoreDouble()
		d.chain = "main"
		if p, err := openDouble(t, d, 0).Position(t.Context()); p.Network != "" || !errors.Is(err, ErrWrongChain) {
			t.Fatal("wrong chain accepted")
		}
	})
	t.Run("one deadline for the whole operation", func(t *testing.T) {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Do not read anything remotely or wait for server closure.
			select {
			case <-r.Context().Done():
			case <-time.After(75 * time.Millisecond):
				w.WriteHeader(503)
			}
		}))
		defer s.Close()
		c, err := NewRegtest(ClientConfig{Endpoint: s.URL, Timeout: 20 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		defer c.CloseIdleConnections()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if p, e := c.Position(ctx); p.Network != "" || !errors.Is(e, context.DeadlineExceeded) {
			t.Fatalf("deadline not preserved: %v", e)
		}
	})
}

func TestRegtestSatoshisNeverRound(t *testing.T) {
	for raw, want := range map[string]uint64{"0": 0, "0.00000000": 0, "0.00000001": 1, "0.01": 1_000_000, "1": 100_000_000,
		"20.12345678": 2_012_345_678, "0.10000000": 10_000_000, "21000000.00000000": maxSats} {
		if got, ok := parseSats([]byte(raw)); !ok || got != want {
			t.Fatalf("wrong exact value for %s", raw)
		}
	}
	for _, raw := range []string{"", "-1", "-0", "+1", "01.2", ".1", "1.", "0.000000001", "0.000000010", "1e-8", "1E1", "null",
		`"1.0"`, "21000000.00000001", "21000001", "50000000000000", "1.0000000x", "0.00 0", "1\n"} {
		if _, ok := parseSats([]byte(raw)); ok {
			t.Fatalf("invalid sats accepted for %q", raw)
		}
	}
}

type headerTimeoutTransport struct{}

func (headerTimeoutTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, context.DeadlineExceeded
}

func TestHeaderTimeoutBeforeContextDeadline(t *testing.T) {
	c, err := NewRegtest(ClientConfig{Endpoint: "http://127.0.0.1:18443", Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport = headerTimeoutTransport{}
	// A provider URL or the underlying HTTP error must never escape.
	if pos, err := c.Position(t.Context()); pos.Network != "" || err != context.DeadlineExceeded {
		t.Fatalf("expected a clean deadline without a position, got %v", err)
	}
}
