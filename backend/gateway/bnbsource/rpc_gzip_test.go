package bnbsource

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"testing"
)

func compressedReply(t *testing.T, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestWorkspaceBNBFullBlockEncodingScope(t *testing.T) {
	const block = "eth_getBlockByNumber"
	full := []any{"0x65", true}
	plain := []byte(`{"jsonrpc":"2.0","id":1,"result":{"number":"0x65"}}`)
	zipped := compressedReply(t, plain)
	for _, tc := range []struct {
		name, method                           string
		params                                 []any
		standalone, preview, identity, allowed bool
	}{
		{name: "number", method: block, params: full, allowed: true},
		{name: "identity response", method: block, params: full, identity: true, allowed: true},
		{name: "standalone", method: block, params: full, standalone: true},
		{name: "buyer", method: block, params: full, preview: true},
		{name: "named block", method: block, params: []any{"latest", true}},
		{name: "header", method: block, params: []any{"0x65", false}},
		{name: "noncanonical", method: block, params: []any{"0x065", true}},
		{name: "block receipts", method: "eth_getBlockReceipts", params: []any{"0x65"}},
		{name: "count", method: "eth_getBlockTransactionCountByHash", params: []any{digest(101)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			h := newHTTPRPC("https://rpc.example.org", cooldownTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				want := "identity"
				if tc.allowed {
					want = "gzip"
				}
				if got := req.Header.Get("Accept-Encoding"); got != want {
					t.Errorf("encoding %q, want %q", got, want)
				}
				header := http.Header{"Content-Type": {"application/json"}}
				b := plain
				if !tc.identity {
					header.Set("Content-Encoding", "GZip")
					b = zipped
				}
				return &http.Response{StatusCode: 200, Header: header, Body: io.NopCloser(bytes.NewReader(b)), ContentLength: -1}, nil
			}))
			h.workspace = !tc.standalone
			var upstream RPC = h
			if tc.preview {
				upstream = &sampleRPC{rpc: h}
			}
			got, err := NewVerifier(upstream).call(t.Context(), tc.method, tc.params...)
			if calls != 1 {
				t.Fatalf("wire requests: %d", calls)
			}
			if tc.allowed {
				if err != nil || string(got) != `{"number":"0x65"}` {
					t.Fatalf("result=%s err=%v", got, err)
				}
			} else if !errors.Is(err, ErrEvidence) || len(got) != 0 {
				t.Fatalf("unsolicited gzip accepted: %v", err)
			}
		})
	}
}

func TestWorkspaceBNBGzipLimitsAndIntegrity(t *testing.T) {
	raw := bytes.Repeat([]byte("0"), 4096)
	wire := compressedReply(t, raw)
	if got, err := decodeFullBlock(wire, 4096); err != nil || !bytes.Equal(got, raw) {
		t.Fatal("exact size rejected")
	}
	if got, err := decodeFullBlock(wire, 4095); !errors.Is(err, ErrLimit) || got != nil {
		t.Fatal("inflated size bypassed the limit")
	}

	ok := compressedReply(t, []byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
	badCRC := bytes.Clone(ok)
	badCRC[len(badCRC)-8] ^= 1
	quota := compressedReply(t, []byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32029,"message":"quota"}}`))
	for _, tc := range []struct {
		name string
		body []byte
		want error
	}{
		{"checksum", badCRC, ErrEvidence},
		{"truncated", ok[:len(ok)-1], ErrEvidence},
		{"empty", nil, ErrEvidence},
		{"trailing", append(bytes.Clone(ok), 0), ErrEvidence},
		{"second member", append(bytes.Clone(ok), compressedReply(t, nil)...), ErrEvidence},
		{"duplicate coding", ok, ErrEvidence},
		{"transparent decompression", ok, ErrEvidence},
		{"declared oversize", ok, ErrLimit},
		{"wrong id", compressedReply(t, []byte(`{"jsonrpc":"2.0","id":2,"result":{}}`)), ErrEvidence},
		{"provider quota", quota, ErrRPCQuota},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls int
			h := newHTTPRPC("https://rpc.example.org", cooldownTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				res := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}}, ContentLength: int64(len(tc.body)), Body: io.NopCloser(bytes.NewReader(tc.body))}
				switch tc.name {
				case "duplicate coding":
					res.Header.Add("Content-Encoding", "identity")
				case "transparent decompression":
					res.Uncompressed = true
				case "declared oversize":
					res.ContentLength = (24 << 20) + 1025
				}
				return res, nil
			}))
			h.workspace = true
			call := func() error { _, err := h.Call(t.Context(), "eth_getBlockByNumber", []any{"0x65", true}); return err }
			if err := call(); !errors.Is(err, tc.want) {
				t.Fatalf("err=%v, want %v", err, tc.want)
			}
			if tc.want == ErrRPCQuota && !errors.Is(call(), ErrRateCooldown) {
				t.Fatal("quota ignored")
			}
			if calls != 1 {
				t.Fatalf("unexpected retry (%d requests)", calls)
			}
		})
	}
}
