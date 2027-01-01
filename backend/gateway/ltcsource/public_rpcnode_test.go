package ltcsource

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend"
)

type publicRPCFixture struct {
	*publicFixture
	results map[string]string
	calls   []string
	fail    string
	status  int
}

const publicRPCInfoRequest = `{"jsonrpc":"1.0","id":"huetix-ltc","method":"getblockchaininfo","params":[]}`

func publicRPCHashRequest(height uint64) string {
	return `{"jsonrpc":"1.0","id":"huetix-ltc","method":"getblockhash","params":[` +
		strconv.FormatUint(height, 10) + `]}`
}

func publicRPCResponse(result string) string {
	return `{"result":` + result + `,"error":null,"id":"huetix-ltc"}`
}

func newPublicRPCFixture(t *testing.T) *publicRPCFixture {
	t.Helper()
	f := &publicRPCFixture{publicFixture: newPublicFixture(t), results: make(map[string]string)}
	f.s = NewPublicLitecoinRPCNode()
	f.s.transport.client.Transport = f
	f.s.transport.spaceInterval, f.s.transport.rpcInterval = 0, 0
	f.results[publicRPCInfoRequest] = publicRPCResponse(fmt.Sprintf(
		`{"chain":"main","blocks":%d,"headers":%d,"bestblockhash":%q,"initialblockdownload":false,"pruned":false}`,
		f.tip, f.tip, f.hashes[f.tip]))
	f.results[publicRPCHashRequest(0)] = publicRPCResponse(strconv.Quote(LitecoinGenesis))
	for height, hash := range f.hashes {
		f.results[publicRPCHashRequest(height)] = publicRPCResponse(strconv.Quote(hash))
	}
	return f
}

func (f *publicRPCFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasPrefix(r.URL.String(), space+"/") || strings.HasPrefix(r.URL.String(), ccNodes+"/") {
		return f.publicFixture.RoundTrip(r)
	}
	if r.Body != nil {
		defer r.Body.Close()
	}
	if r.URL.String() != "https://public-litecoin-mainnet.rpcnode.dev" || r.Method != http.MethodPost || r.Body == nil ||
		r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" ||
		r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Accept-Encoding") != "identity" ||
		r.Header.Get("Cache-Control") != "no-cache" ||
		r.UserAgent() != "Huetix/"+backend.Version+" (public block reader)" {
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		return nil, errors.New("unexpected request")
	}
	request, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	f.calls = append(f.calls, string(request))
	body, ok := f.results[string(request)]
	if !ok {
		f.t.Errorf("unexpected RPCNode request %s", request)
		return nil, errors.New("unexpected RPCNode request")
	}
	resp := &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{}, Request: r,
		Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)),
	}
	if string(request) == f.fail {
		resp.StatusCode = f.status
		resp.Header.Set("Retry-After", "170")
		if f.status == http.StatusTemporaryRedirect {
			resp.Header.Set("Location", "https://other.example.invalid/")
		}
	}
	return resp, nil
}

func TestPublicRPCNodeLinkedWindows(t *testing.T) {
	f := newPublicRPCFixture(t)
	for height := f.tip - 29; height <= f.tip; height++ {
		p, err := f.s.Position(t.Context())
		if err != nil || p.TipHeight != f.tip || p.TipHash != f.hashes[f.tip] ||
			p.Network != NetworkLitecoin || p.HeaderHeight != f.tip {
			t.Fatal(p, err)
		}
		first := len(f.calls)
		prev, err := f.s.HashAt(t.Context(), height-1)
		if err != nil || prev != f.hashes[height-1] {
			t.Fatal(height, prev, err)
		}
		block, err := f.s.ReadBlock(t.Context(), height)
		if err != nil || block.Hash != f.hashes[height] || block.ParentHash != prev ||
			len(block.Outputs) != 1 || block.Outputs[0].Satoshis != 501 {
			t.Fatal(height, block.Hash, err)
		}
		if height-1 < f.tip-9 {
			if len(f.calls) != first+1 || f.calls[first] != publicRPCHashRequest(height-1+8) {
				t.Fatalf("height %d historical anchor: %v", height, f.calls[first:])
			}
		} else if len(f.calls) != first {
			t.Fatalf("height %d used a separate anchor inside the tip window: %v", height, f.calls[first:])
		}
	}
	if len(f.calls) < 2 || f.calls[0] != publicRPCHashRequest(0) || f.calls[1] != publicRPCInfoRequest {
		t.Fatalf("unexpected initial anchor sequence %v", f.calls)
	}
}

func TestPublicRPCNodeRejectsInvalidAnchor(t *testing.T) {
	for _, tc := range []struct {
		name, old, replacement string
		want                   error
	}{
		{"duplicate result", `{"result":`, `{"result":null,"result":`, ErrInvalid},
		{"duplicate status", `"chain":"main"`, `"chain":"test","chain":"main"`, ErrInvalid},
		{"wrong ID", `"huetix-ltc"`, `"other"`, ErrInvalid},
		{"RPC failed", `"error":null`, `"error":{"code":-1}`, ErrInvalid},
		{"missing error", `"error":null,`, "", ErrInvalid},
		{"trailing data", `"id":"huetix-ltc"}`, `"id":"huetix-ltc"} {}`, ErrInvalid},
		{"wrong chain", `"chain":"main"`, `"chain":"test"`, ErrWrongChain},
		{"synchronizing", `"initialblockdownload":false`, `"initialblockdownload":true`, ErrUnavailable},
		{"headers ahead", `"headers":3200000`, `"headers":3200001`, ErrUnavailable},
		{"malformed best hash", `"bestblockhash":"`, `"bestblockhash":"f`, ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPublicRPCFixture(t)
			valid := f.results[publicRPCInfoRequest]
			replacement := strings.Replace(valid, tc.old, tc.replacement, 1)
			if valid == replacement {
				t.Fatal("fixture mutation missing")
			}
			f.results[publicRPCInfoRequest] = replacement
			if pos, err := f.s.Position(t.Context()); !errors.Is(err, tc.want) || pos.TipHeight != 0 || f.s.headers != nil {
				t.Fatal(pos, err)
			}
			f.results[publicRPCInfoRequest] = valid
			if _, err := f.s.Position(t.Context()); err != nil {
				t.Fatal("recovery", err)
			}
		})
	}
}

func TestPublicRPCNodeDisagreementInvalidatesObservation(t *testing.T) {
	f := newPublicRPCFixture(t)
	genesis := publicRPCHashRequest(0)
	f.results[genesis] = publicRPCResponse(strconv.Quote(f.hashes[f.tip]))
	if _, err := f.s.Position(t.Context()); !errors.Is(err, ErrWrongChain) {
		t.Fatal("unrecognized genesis", err)
	}
	f.results[genesis] = publicRPCResponse(strconv.Quote(LitecoinGenesis))
	validTip := f.results[publicRPCInfoRequest]
	f.results[publicRPCInfoRequest] = strings.Replace(validTip, f.hashes[f.tip], f.hashes[f.tip-1], 1)
	if _, err := f.s.Position(t.Context()); !errors.Is(err, ErrChainChanged) {
		t.Fatal("disagreeing tip", err)
	}
	f.results[publicRPCInfoRequest] = validTip
	if _, err := f.s.Position(t.Context()); err != nil {
		t.Fatal(err)
	}
	height := f.tip - 20
	anchor := publicRPCHashRequest(height + 8)
	f.results[anchor] = publicRPCResponse(strconv.Quote(f.hashes[height+7]))
	if hash, err := f.s.HashAt(t.Context(), height); !errors.Is(err, ErrChainChanged) || hash != "" || f.s.headers != nil {
		t.Fatal("disagreeing historical anchor", hash, err)
	}
	if _, err := f.s.ReadBlock(t.Context(), f.tip); !errors.Is(err, ErrUnavailable) {
		t.Fatal("previous observation retained", err)
	}
}

func TestPublicRPCNodeTransportLimits(t *testing.T) {
	f := newPublicRPCFixture(t)
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusTemporaryRedirect} {
		f.fail, f.status = publicRPCInfoRequest, status
		before := time.Now()
		if _, err := f.s.Position(t.Context()); !errors.Is(err, ErrUnavailable) {
			t.Fatal(status, err)
		}
		if status != http.StatusTemporaryRedirect {
			if f.s.transport.paused.Before(before.Add(170 * time.Second)) {
				t.Fatal("retry-after ignored", status)
			}
			rpcCalls, spaceCalls := len(f.calls), f.publicFixture.calls
			if _, err := f.s.Position(t.Context()); !errors.Is(err, ErrUnavailable) ||
				len(f.calls) != rpcCalls || f.publicFixture.calls != spaceCalls {
				t.Fatal("request during pause", status, err)
			}
		}
		f.s.transport.paused = time.Time{}
	}
	f.fail = ""
	f.results[publicRPCInfoRequest] = strings.Repeat("a", headerLimit+1)
	if _, err := f.s.Position(t.Context()); !errors.Is(err, ErrResponseLimit) || f.s.headers != nil {
		t.Fatal("oversize response", err)
	}
	p := newPublicTransport()
	if e := p.pace(t.Context(), rpcNode); e != nil {
		t.Fatal(e)
	}
	if p.rpcInterval < 500*time.Millisecond || p.rpcInterval > time.Second || p.rpcNext.IsZero() ||
		!p.budget.IsZero() || !p.spaceNext.IsZero() {
		t.Fatal("RPCNode pacing is outside the intended range or shares provider budget")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.pace(ctx, rpcNode); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
