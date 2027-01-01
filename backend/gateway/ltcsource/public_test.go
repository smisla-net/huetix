package ltcsource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/btcsuite/btcd/wire"
	"github.com/smisla-net/huetix/backend"
)

// A strict transport fixture keeps the production hostnames and refuses
// unexpected requests. Every transaction and header is synthetic.
type publicFixture struct {
	t      *testing.T
	s      *PublicLitecoin
	tip    uint64
	hashes map[uint64]string
	data   map[string][]byte
	target string
	status int
	after  string
	calls  int
}

func (f *publicFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	f.calls++
	url := r.URL.String()
	body, present := f.data[url]
	if !present || r.Method != "GET" || r.Body != nil || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Cache-Control") != "no-cache" ||
		r.UserAgent() != "Huetix/"+backend.Version+" (public block reader)" {
		f.t.Errorf("unexpected request %s %s", r.Method, url)
		return nil, errors.New("unexpected request")
	}
	resp := &http.Response{StatusCode: 200, Header: http.Header{}, Request: r, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body))}
	if f.target == url {
		resp.StatusCode = f.status
		resp.Header.Set("Retry-After", f.after)
		if f.status == 302 {
			resp.Header.Set("Location", "https://other.example.invalid/")
		}
	}
	return resp, nil
}

func newPublicFixture(t *testing.T) *publicFixture {
	t.Helper()
	f := &publicFixture{t: t, s: NewPublicLitecoin(), tip: 3_200_000, hashes: map[uint64]string{}, data: map[string][]byte{}}
	f.s.transport.client.Transport = f
	f.s.transport.refill, f.s.transport.spaceInterval, f.s.transport.cypherInterval = 0, 0, 0
	f.data[space+"/block-height/0"] = []byte(LitecoinGenesis + "\n")
	f.data[cypher+"/blocks/0?limit=1"] = []byte(fmt.Sprintf(`{"hash":"%s","height":0}`, LitecoinGenesis))
	parent := strings.Repeat("ab", 32)
	fields := make(map[uint64]map[string]any)
	for n := f.tip - 32; n <= f.tip; n++ {
		raw, hash := publicTestBlock(t, n, parent)
		var h wire.BlockHeader
		if e := h.Deserialize(bytes.NewReader(raw)); e != nil {
			t.Fatal(e)
		}
		fields[n] = map[string]any{"height": n, "id": hash, "previousblockhash": parent, "merkle_root": h.MerkleRoot.String(), "timestamp": h.Timestamp.Unix(), "nonce": h.Nonce, "bits": h.Bits, "version": h.Version}
		f.hashes[n] = hash
		f.data[fmt.Sprintf("%s/block-height/%d", space, n)] = []byte(hash)
		f.data[fmt.Sprintf("%s/blocks/%d?limit=1", cypher, n)] = []byte(fmt.Sprintf(`{"height":%d,"hash":"%s"}`, n, hash))
		f.data[space+"/block/"+hash+"/raw"] = raw
		parent = hash
	}
	f.data[cypher] = []byte(fmt.Sprintf(`{"name":"LTC.main","hash":"%s","height":%d}`, parent, f.tip))
	for n := f.tip - 23; n <= f.tip; n++ {
		var page []map[string]any
		for i := uint64(0); i < 10; i++ {
			page = append(page, fields[n-i])
		}
		payload, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		f.data[space+"/blocks/"+strconv.FormatUint(n, 10)] = payload
		if n == f.tip {
			f.data[space+"/blocks"] = payload
		}
	}
	return f
}

func TestPublicPairLinkedWindows(t *testing.T) {
	f := newPublicFixture(t)
	ctx := context.Background()
	if _, e := f.s.ReadBlock(ctx, f.tip); !errors.Is(e, ErrUnavailable) {
		t.Fatal("unanchored read", e)
	}
	for height := f.tip - 29; height <= f.tip; height++ {
		p, e := f.s.Position(ctx)
		if e != nil || p.TipHeight != f.tip || p.TipHash != f.hashes[f.tip] || p.Network != NetworkLitecoin || p.HeaderHeight != p.TipHeight {
			t.Fatal(p, e)
		}
		prev, e := f.s.HashAt(ctx, height-1)
		if e != nil || prev != f.hashes[height-1] {
			t.Fatal(height, prev, e)
		}
		b, e := f.s.ReadBlock(ctx, height)
		if e != nil || b.Hash != f.hashes[height] || prev != b.ParentHash || len(b.Outputs) != 1 || b.Outputs[0].Satoshis != 501 {
			t.Fatal(height, e)
		}
		if cur, e := f.s.HashAt(ctx, height); e != nil || cur != b.Hash {
			t.Fatal(height, e)
		}
	}
	f.s.until = time.Now().Add(-time.Second)
	if _, e := f.s.ReadBlock(ctx, f.tip); !errors.Is(e, ErrUnavailable) {
		t.Fatal("expired association", e)
	}
}

func TestPublicPairDisagreement(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(*publicFixture)
		want error
	}{
		{"wrong genesis", func(f *publicFixture) { f.data[space+"/block-height/0"] = []byte(f.hashes[f.tip]) }, ErrWrongChain},
		{"wrong network", func(f *publicFixture) {
			f.data[cypher] = bytes.Replace(f.data[cypher], []byte("LTC.main"), []byte("BTC.main"), 1)
		}, ErrWrongChain},
		{"tip heights differ", func(f *publicFixture) {
			f.data[space+"/blocks"] = f.data[space+"/blocks/"+strconv.FormatUint(f.tip-1, 10)]
		}, ErrPublicTipHeight},
		{"tip hashes differ", func(f *publicFixture) {
			f.data[cypher] = bytes.Replace(f.data[cypher], []byte(f.hashes[f.tip]), []byte(f.hashes[f.tip-1]), 1)
		}, ErrPublicTipHash},
		{"ambiguous JSON", func(f *publicFixture) {
			f.data[cypher] = bytes.Replace(f.data[cypher], []byte("{"), []byte(`{"name":"LTC.main",`), 1)
		}, ErrInvalid},
		{"torn page", func(f *publicFixture) {
			key := space + "/blocks"
			f.data[key] = bytes.Replace(f.data[key], []byte(f.hashes[f.tip-6]), []byte(f.hashes[f.tip-10]), 1)
		}, ErrInvalid},
		{"tampered header", func(f *publicFixture) {
			key := space + "/blocks"
			f.data[key] = bytes.Replace(f.data[key], []byte(`"bits":`), []byte(`"bits":999,"ignored":`), 1)
		}, ErrInvalid},
		{"oversize", func(f *publicFixture) { f.data[cypher] = make([]byte, headerLimit+1) }, ErrResponseLimit},
		{"redirect", func(f *publicFixture) { f.status = 302; f.target = cypher }, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPublicFixture(t)
			tc.fail(f)
			got, err := f.s.Position(t.Context())
			if !errors.Is(err, tc.want) || got.TipHeight != 0 || f.s.headers != nil {
				t.Fatal(got, err)
			}
			if errors.Is(tc.want, ErrChainChanged) && !errors.Is(err, ErrChainChanged) {
				t.Fatalf("lost chain disagreement classification: %v", err)
			}
		})
	}
}

func TestPublicPairChangesDuringRead(t *testing.T) {
	ctx := context.Background()
	f := newPublicFixture(t)
	if _, e := f.s.Position(ctx); e != nil {
		t.Fatal(e)
	}
	f.data[fmt.Sprintf("%s/block-height/%d", space, f.tip)] = []byte(f.hashes[f.tip-1])
	b, e := f.s.ReadBlock(ctx, f.tip)
	if !errors.Is(e, ErrChainChanged) || len(b.Outputs) != 0 || f.s.headers != nil {
		t.Fatal("changed during read", e)
	}
	if _, e = f.s.Position(ctx); e != nil {
		t.Fatal(e)
	}
	anchor := fmt.Sprintf("%s/blocks/%d?limit=1", cypher, f.tip-12)
	f.data[anchor] = bytes.Replace(f.data[anchor], []byte(f.hashes[f.tip-12]), []byte(f.hashes[f.tip-13]), 1)
	if _, e = f.s.HashAt(ctx, f.tip-20); !errors.Is(e, ErrChainChanged) {
		t.Fatal("non-canonical historical window", e)
	}
}

func TestPublicPairRateLimit(t *testing.T) {
	f := newPublicFixture(t)
	ctx := context.Background()
	if _, e := f.s.Position(ctx); e != nil {
		t.Fatal(e)
	}
	f.target, f.status, f.after = cypher, 429, "170"
	before := time.Now()
	if _, e := f.s.Position(ctx); !errors.Is(e, ErrUnavailable) || !errors.Is(e, ErrPublicRateLimit) || f.s.transport.paused.Before(before.Add(170*time.Second)) {
		t.Fatal("retry-after", e)
	}
	n := f.calls
	if _, e := f.s.Position(ctx); !errors.Is(e, ErrUnavailable) || !errors.Is(e, ErrPublicPaused) || f.calls != n || f.s.headers != nil {
		t.Fatal("continued after 429", e)
	}
	f.s.transport.paused = time.Time{}
	f.target, f.status, f.after = space+"/blocks", 503, time.Now().UTC().Add(5*time.Minute).Format(http.TimeFormat)
	if _, e := f.s.Position(ctx); !errors.Is(e, ErrUnavailable) || !errors.Is(e, ErrPublicBusy) || time.Until(f.s.transport.paused) < 4*time.Minute {
		t.Fatal("http date", e)
	}
	f.s.transport.paused = time.Time{}
	f.target = ""
	if _, e := f.s.Position(ctx); e != nil {
		t.Fatal("did not recover", e)
	}
	p := newPublicTransport()
	p.cypherInterval = 0
	for range 3 {
		if e := p.pace(ctx, cypher); e != nil {
			t.Fatal(e)
		}
	}
	if time.Until(p.budget) < 39*time.Second {
		t.Fatal("request budget did not apply")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := p.pace(cancelled, cypher); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
