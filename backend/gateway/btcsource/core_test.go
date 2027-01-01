package btcsource

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"testing"
)

func TestCoreSourceBindsOutputsToRawBlock(t *testing.T) {
	fixture := publicBlockFixture(t)
	client, err := NewPublicCore(ClientConfig{Endpoint: "https://node.gateway.org/rpc", Username: "readonly", Password: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	client.http.Transport = publicRoundTrip(func(r *http.Request) (*http.Response, error) {
		user, pass, ok := r.BasicAuth()
		if r.URL.Host != "node.gateway.org" || r.URL.Path != "/rpc" || !ok || user != "readonly" || pass != "synthetic" {
			t.Fatal("unexpected RPC target or basic authentication")
		}
		var req struct {
			Method command           `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Fatal("invalid RPC request")
		}
		var result any
		switch req.Method {
		case blockHash:
			if len(req.Params) != 1 {
				t.Fatal("unexpected block hash request")
			}
			switch string(req.Params[0]) {
			case "0":
				result = BitcoinGenesis
			case strconv.Itoa(sampleHeight):
				result = fixture.target[0]
			case strconv.Itoa(sampleHeight - 1):
				result = testParentHash
			default:
				t.Fatal("unexpected height")
			}
		case fullBlock:
			if len(req.Params) != 2 || string(req.Params[0]) != `"`+fixture.target[0]+`"` || string(req.Params[1]) != "0" {
				t.Fatal("Core must return raw block bytes for output verification")
			}
			var raw bytes.Buffer
			if fixture.block.Serialize(&raw) != nil {
				t.Fatal("fixture serialization")
			}
			result = hex.EncodeToString(raw.Bytes())
		default:
			t.Fatal("unexpected RPC method")
		}
		raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(raw)), ContentLength: int64(len(raw))}, nil
	})
	block, err := client.ReadBlock(t.Context(), sampleHeight)
	if err != nil || len(block.Outputs) != 4 || block.Outputs[1].Satoshis != 537 {
		t.Fatalf("valid Core fixture refused %v", err)
	}
	fixture.block.Transactions[1].TxOut[0].Value++
	if _, err := client.ReadBlock(t.Context(), sampleHeight); !errors.Is(err, ErrInvalid) {
		t.Fatal("tampered output accepted under the original block header")
	}
}
