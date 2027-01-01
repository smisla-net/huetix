package btcsource

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
)

const sampleHeight = 900_000

type publicRoundTrip func(*http.Request) (*http.Response, error)

func (fn publicRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

type publicFixture struct {
	block   wire.MsgBlock
	txID    string
	genesis [2]string
	tips    [2]string
	target  [2]string
	parent  [2]string
	reads   [2]int
	rawGets int
	reorg   bool
	tamper  bool
	status  int
}

func publicBlockFixture(t *testing.T) *publicFixture {
	t.Helper()
	tip := strconv.Itoa(sampleHeight)
	d := &publicFixture{genesis: [2]string{BitcoinGenesis, BitcoinGenesis},
		tips: [2]string{tip, tip}, parent: [2]string{testParentHash, testParentHash}}
	parent, err := chainhash.NewHashFromStr(testParentHash)
	if err != nil {
		t.Fatal(err)
	}
	coinbase := wire.NewMsgTx(1)
	coinbase.AddTxIn(wire.NewTxIn(&wire.OutPoint{Index: math.MaxUint32}, []byte{3, 0xa0, 0xbb, 0x0d}, nil))
	coinbase.AddTxOut(wire.NewTxOut(312_500_000, []byte{0x51}))
	one, two := wire.NewMsgTx(2), wire.NewMsgTx(2)
	inputA, err := chainhash.NewHashFromStr(testInputTxID)
	if err != nil {
		t.Fatal(err)
	}
	one.AddTxIn(wire.NewTxIn(&wire.OutPoint{Hash: *inputA, Index: 0}, nil, wire.TxWitness{{0x01}}))
	two.AddTxIn(wire.NewTxIn(&wire.OutPoint{Hash: *inputA, Index: 1}, nil, nil))
	for _, scriptHex := range []string{testScriptA, testScriptB} {
		script, err := hex.DecodeString(scriptHex)
		if err != nil {
			t.Fatal(err)
		}
		one.AddTxOut(wire.NewTxOut(537, script))
	}
	two.AddTxOut(wire.NewTxOut(12_000, []byte{0x51}))
	d.txID = one.TxHash().String()
	combine := func(a, b chainhash.Hash) chainhash.Hash {
		payload := make([]byte, 0, 64)
		payload = append(payload, a[:]...)
		payload = append(payload, b[:]...)
		return chainhash.DoubleHashH(payload)
	}
	root := combine(combine(coinbase.TxHash(), one.TxHash()), combine(two.TxHash(), two.TxHash()))
	d.block = wire.MsgBlock{
		Header:       wire.BlockHeader{Version: 0x20000000, PrevBlock: *parent, MerkleRoot: root, Timestamp: time.Unix(1747440000, 0)},
		Transactions: []*wire.MsgTx{coinbase, one, two},
	}
	hash := d.block.BlockHash().String()
	d.target = [2]string{hash, hash}
	return d
}

func (d *publicFixture) client(t *testing.T) *PublicBitcoin {
	t.Helper()
	c := NewPublicBitcoin()
	c.interval = 0
	c.http.Transport = publicRoundTrip(func(r *http.Request) (*http.Response, error) {
		index := 0
		switch r.URL.Host {
		case "blockstream.info":
		case "mempool.space":
			index = 1
		default:
			t.Fatalf("unexpected provider %q", r.URL.Host)
		}
		if r.URL.Scheme != "https" || r.Method != http.MethodGet || r.URL.RawQuery != "" ||
			r.Header.Get("Authorization") != "" || r.Header.Get("Cache-Control") != "no-cache" {
			t.Fatal("public request differs from fixed read-only HTTPS contract")
		}
		resp := &http.Response{StatusCode: http.StatusOK, ContentLength: -1}
		var body string
		switch r.URL.Path {
		case "/api/block-height/0":
			body = d.genesis[index]
		case "/api/blocks/tip/height":
			body = d.tips[index]
		case "/api/block-height/" + strconv.Itoa(sampleHeight):
			d.reads[index]++
			body = d.target[index]
			if d.reorg && d.reads[index] > 1 {
				body = testOtherHash
			}
		case "/api/block-height/" + strconv.Itoa(sampleHeight-1):
			body = d.parent[index]
		case "/api/block/" + d.block.BlockHash().String() + "/raw":
			if index != 0 {
				t.Fatal("requested a duplicate raw block")
			}
			d.rawGets++
			if d.status != 0 {
				resp.StatusCode = d.status
				resp.Header = http.Header{"Retry-After": {"20"}}
				break
			}
			if d.tamper {
				d.block.Transactions[1].TxOut[0].Value++
			}
			var w bytes.Buffer
			if err := d.block.Serialize(&w); err != nil {
				t.Fatal(err)
			}
			resp.Body = io.NopCloser(&w)
			return resp, nil
		default:
			t.Fatalf("unexpected request path %q", r.URL.Path)
		}
		resp.Body = io.NopCloser(strings.NewReader(body + "\n"))
		return resp, nil
	})
	t.Cleanup(c.CloseIdleConnections)
	return c
}

func TestPublicBitcoinAgreementAndVerifiedOutputs(t *testing.T) {
	d := publicBlockFixture(t)
	c := d.client(t)
	pos, err := c.Position(t.Context())
	if err != nil || pos != (Position{Network: NetworkBitcoin, TipHeight: sampleHeight, HeaderHeight: sampleHeight, TipHash: d.target[0]}) {
		t.Fatalf("unexpected tip %+v, %v", pos, err)
	}
	hash, err := c.HashAt(t.Context(), sampleHeight)
	if err != nil || hash != d.target[0] {
		t.Fatalf("unexpected active hash %q, %v", hash, err)
	}
	block, err := c.ReadBlock(t.Context(), sampleHeight)
	if err != nil || block.Height != sampleHeight || block.Hash != hash || block.ParentHash != testParentHash ||
		block.Network != NetworkBitcoin || len(block.Outputs) != 4 || !block.Outputs[0].Coinbase || d.rawGets != 1 {
		t.Fatalf("unexpected outputs %+v, %v", block, err)
	}
	for i, script := range []string{testScriptA, testScriptB} {
		got := block.Outputs[i+1]
		want := Output{Outpoint: Outpoint{Network: NetworkBitcoin, TxID: d.txID, Vout: uint32(i)},
			TxPosition: 1, ScriptPubKey: script, Satoshis: 537}
		if got != want {
			t.Fatalf("unexpected payment output %+v, want %+v", got, want)
		}
	}
}

func TestPublicBitcoinPositionRejectsSplitGenesis(t *testing.T) {
	d := publicBlockFixture(t)
	d.genesis[1] = RegtestGenesis
	pos, err := d.client(t).Position(t.Context())
	if !errors.Is(err, ErrWrongChain) || errors.Is(err, ErrChainChanged) || pos != (Position{}) || d.reads != [2]int{} {
		t.Fatalf("position=%+v reads=%v error=%v", pos, d.reads, err)
	}
}

func TestPublicBitcoinConnectionRetry(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fault    error
		attempts int
		want     error
	}{
		{"disconnect", io.EOF, 2, nil},
		{"timeout", os.ErrDeadlineExceeded, 2, nil},
		{"reset", syscall.ECONNRESET, 2, nil},
		{"still down", io.ErrUnexpectedEOF, 2, ErrPublicDisconnected},
		{"still timing out", os.ErrDeadlineExceeded, 2, ErrUnavailable},
		{"disagreement", io.EOF, 2, ErrChainChanged},
		{"untrusted certificate", x509.UnknownAuthorityError{}, 1, ErrUnavailable},
		{"cancelled", io.EOF, 1, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := publicBlockFixture(t)
			if tc.want == ErrChainChanged {
				d.target[1] = testOtherHash
			}
			c := d.client(t)
			c.interval = 5 * time.Millisecond
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var nextAllowed time.Time
			var deadline time.Time
			requests := 0
			base := c.http.Transport
			c.http.Transport = publicRoundTrip(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() == mempoolAPI+"/block-height/"+strconv.Itoa(sampleHeight) {
					requests++
					if requests == 1 {
						if tc.want == context.Canceled {
							cancel()
						}
						nextAllowed = c.providers[1].nextQuery
						deadline, _ = r.Context().Deadline()
						return nil, tc.fault
					}
					if end, ok := r.Context().Deadline(); !ok || !end.Equal(deadline) || time.Now().Before(nextAllowed) {
						t.Fatal("retry lost the pacing or the original deadline")
					}
					if tc.name == "still down" || tc.name == "still timing out" {
						return nil, tc.fault
					}
				}
				return base.RoundTrip(r)
			})
			got, err := c.Position(ctx)
			if !errors.Is(err, tc.want) || errors.Is(err, ErrPublicDisconnected) != (tc.want == ErrPublicDisconnected) ||
				requests != tc.attempts ||
				(err != nil && got != (Position{})) || (err == nil && got.TipHash != d.target[0]) {
				t.Fatalf("after %d attempts: %+v %v", requests, got, err)
			}
		})
	}
}

func TestPublicBitcoinIncompleteHTTPResponse(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			for _, firstDrop := range []bool{false, true} {
				name := "initial response"
				if firstDrop {
					name = "response on retry"
				}
				t.Run(name, func(t *testing.T) {
					c := NewPublicBitcoin()
					c.providers[0].url = "http://fixture.invalid"
					c.interval = 0
					var requests atomic.Int32
					var readErr error
					transport := &http.Transport{
						DisableKeepAlives: true,
						DialContext: func(context.Context, string, string) (net.Conn, error) {
							if requests.Add(1) == 1 && firstDrop {
								return nil, syscall.ECONNRESET
							}
							client, server := net.Pipe()
							go func() {
								defer server.Close()
								_ = server.SetDeadline(time.Now().Add(2 * time.Second))
								req, err := http.ReadRequest(bufio.NewReader(server))
								if err != nil {
									return
								}
								_ = req.Body.Close()
								// Missing the final empty line after the headers.
								_, _ = io.WriteString(server, "HTTP/1.1 "+strconv.Itoa(status)+" "+
									http.StatusText(status)+"\r\nRetry-After: 20\r\n")
							}()
							return client, nil
						},
					}
					t.Cleanup(transport.CloseIdleConnections)
					c.http.Transport = publicRoundTrip(func(r *http.Request) (*http.Response, error) {
						resp, err := transport.RoundTrip(r)
						readErr = err
						return resp, err
					})
					wantRequests := int32(1)
					if firstDrop {
						wantRequests++
					}
					_, err := c.get(t.Context(), 0, "/blocks/tip/height", 32)
					if err != ErrUnavailable || !errors.Is(readErr, io.ErrUnexpectedEOF) || requests.Load() != wantRequests {
						t.Fatalf("error=%v transport=%v attempts=%d, want incomplete response after %d", err, readErr, requests.Load(), wantRequests)
					}
				})
			}
		})
	}
}

func TestPublicBitcoinRawDisconnectClassification(t *testing.T) {
	for _, tc := range []struct {
		name     string
		raw      bool
		body     bool
		want     error
		attempts int
	}{
		{"raw request disconnected", true, false, ErrPublicRawDisconnected, 2},
		{"raw body truncated", true, true, ErrUnavailable, 1},
		{"anchor request disconnected", false, false, ErrPublicDisconnected, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := publicBlockFixture(t)
			c := d.client(t)
			target := mempoolAPI + "/block-height/" + strconv.Itoa(sampleHeight)
			if tc.raw {
				target = blockstreamAPI + "/block/" + d.target[0] + "/raw"
			}
			base := c.http.Transport
			attempts := 0
			c.http.Transport = publicRoundTrip(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != target {
					return base.RoundTrip(r)
				}
				attempts++
				if tc.body {
					return &http.Response{StatusCode: http.StatusOK, ContentLength: 20,
						Body: io.NopCloser(strings.NewReader("partial"))}, nil
				}
				return nil, syscall.ECONNRESET
			})
			b, err := c.ReadBlock(t.Context(), sampleHeight)
			if err != tc.want || !errors.Is(err, ErrUnavailable) || b.Hash != "" || attempts != tc.attempts {
				t.Fatalf("attempts=%d block=%+v error=%v", attempts, b, err)
			}
		})
	}
}

func TestPublicBitcoinStatusClassification(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   error
	}{{429, ErrPublicRateLimit}, {503, ErrPublicBusy}, {502, ErrUnavailable}} {
		d := publicBlockFixture(t)
		d.status = tc.status
		c := d.client(t)
		before := time.Now()
		b, err := c.ReadBlock(t.Context(), sampleHeight)
		if err != tc.want || !errors.Is(err, ErrUnavailable) || b.Hash != "" || d.rawGets != 1 {
			t.Fatalf("HTTP %d classified as %v", tc.status, err)
		}
		if tc.status == http.StatusTooManyRequests && c.providers[0].nextQuery.Before(before.Add(20*time.Second)) {
			t.Fatal("complete 429 did not retain Retry-After")
		}
	}
}

func TestPublicBitcoinRefusesInconsistentEvidence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		change   func(*publicFixture)
		want     error
		wantGets int
	}{
		{"wrong chain", func(d *publicFixture) { d.genesis = [2]string{RegtestGenesis, RegtestGenesis} }, ErrWrongChain, 0},
		{"differing hash", func(d *publicFixture) { d.target[1] = testOtherHash }, ErrChainChanged, 0},
		{"differing parent", func(d *publicFixture) { d.parent[1] = testOtherHash }, ErrChainChanged, 0},
		{"unlinked header", func(d *publicFixture) { d.parent = [2]string{testOtherHash, testOtherHash} }, ErrChainChanged, 1},
		{"tampered output amount", func(d *publicFixture) { d.tamper = true }, ErrInvalid, 1},
		{"wrong coinbase height", func(d *publicFixture) { d.block.Transactions[0].TxIn[0].SignatureScript[1]++ }, ErrInvalid, 1},
		{"public provider throttling", func(d *publicFixture) { d.status = http.StatusTooManyRequests }, ErrUnavailable, 1},
		{"active chain change after download", func(d *publicFixture) { d.reorg = true }, ErrChainChanged, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := publicBlockFixture(t)
			tc.change(d)
			got, err := d.client(t).ReadBlock(t.Context(), sampleHeight)
			if !errors.Is(err, tc.want) || got.Network != "" || got.Outputs != nil || d.rawGets != tc.wantGets {
				t.Fatalf("unexpected block %+v, %v, raw reads %d", got, err, d.rawGets)
			}
		})
	}
	t.Run("differing tip heights", func(t *testing.T) {
		d := publicBlockFixture(t)
		d.tips[1] = strconv.Itoa(sampleHeight + 1)
		got, err := d.client(t).Position(t.Context())
		if !errors.Is(err, ErrChainChanged) || got.Network != "" {
			t.Fatalf("unexpected position %+v, %v", got, err)
		}
	})
}
