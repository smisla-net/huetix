package ltcsource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func publicFullBlockRequest(hash string) string {
	return fmt.Sprintf(`{"jsonrpc":"1.0","id":"huetix-ltc","method":"getblock","params":["%s",2]}`, hash)
}

func archivedHeader(height uint64) string {
	return ccNodes + "/block/height/" + strconv.FormatUint(height, 10)
}

// All requests outside this exact pair, including requests containing an
// address or transaction ID, fail in the fixture transport.
func newArchiveFixture(t *testing.T) *publicRPCFixture {
	t.Helper()
	f := newPublicRPCFixture(t)
	f.s = NewPublicLitecoinArchive()
	f.s.transport.client.Transport = f
	f.s.transport.spaceInterval, f.s.transport.rpcInterval = 0, 0
	data := map[string][]byte{
		archivedHeader(0):       []byte(fmt.Sprintf(`{"height":0,"id":%q}`, LitecoinGenesis)),
		ccNodes + "/blocks/tip": []byte(fmt.Sprintf(`{"height":%d,"hash":%q,"synced":true}`, f.tip, f.hashes[f.tip])),
	}
	for _, n := range []uint64{f.tip, f.tip - 10, f.tip - 20} {
		var items []json.RawMessage
		if err := json.Unmarshal(f.data[fmt.Sprintf("%s/blocks/%d", space, n)], &items); err != nil || len(items) != 10 {
			t.Fatal(err)
		}
		for i, raw := range items {
			data[archivedHeader(n-uint64(i))] = raw
		}
	}
	f.data = data
	for _, height := range []uint64{f.tip - 26, f.tip - 1, f.tip} {
		_, hash, block := publicCoreTestFixture(t, height, f.hashes[height-1], publicTestTransactions(t, height))
		if hash != f.hashes[height] {
			t.Fatal("fixture reassembly")
		}
		f.results[publicFullBlockRequest(hash)] = publicRPCResponse(string(marshalPublicCoreFixture(t, block)))
	}
	return f
}

func TestArchivePublicReader(t *testing.T) {
	f := newArchiveFixture(t)
	ctx := t.Context()
	for _, n := range []uint64{f.tip - 26, f.tip - 1, f.tip} {
		pos, err := f.s.Position(ctx)
		if err != nil || pos.TipHash != f.hashes[f.tip] || pos.HeaderHeight != f.tip || pos.TipHeight != f.tip {
			t.Fatal(n, pos, err)
		}
		hash, err := f.s.HashAt(ctx, n-1)
		if err != nil || hash != f.hashes[n-1] {
			t.Fatal(n, err)
		}
		b, err := f.s.ReadBlock(ctx, n)
		if err != nil || b.Hash != f.hashes[n] || b.ParentHash != hash || len(b.Outputs) != 1 || b.Outputs[0].Satoshis != 501 {
			t.Fatal(n, err)
		}
		after, err := f.s.HashAt(ctx, n)
		if err != nil || after != b.Hash {
			t.Fatal(n, err)
		}
	}
}

func TestArchiveRequiresTwoLiveSources(t *testing.T) {
	for _, tt := range []struct {
		name    string
		corrupt func(*publicRPCFixture)
		want    error
	}{
		{"wrong genesis", func(f *publicRPCFixture) {
			f.data[archivedHeader(0)] = []byte(fmt.Sprintf(`{"height":0,"id":%q}`, f.hashes[f.tip]))
		}, ErrWrongChain},
		{"RPC genesis", func(f *publicRPCFixture) {
			f.results[publicRPCHashRequest(0)] = publicRPCResponse(strconv.Quote(f.hashes[f.tip]))
		}, ErrWrongChain},
		{"unsynced", func(f *publicRPCFixture) {
			k := ccNodes + "/blocks/tip"
			f.data[k] = []byte(strings.Replace(string(f.data[k]), "true", "false", 1))
		}, ErrUnavailable},
		{"absent sync", func(f *publicRPCFixture) {
			k := ccNodes + "/blocks/tip"
			f.data[k] = []byte(strings.Replace(string(f.data[k]), "true", "null", 1))
		}, ErrInvalid},
		{"27 blocks behind", func(f *publicRPCFixture) {
			f.data[ccNodes+"/blocks/tip"] = []byte(fmt.Sprintf(`{"height":%d,"hash":%q,"synced":true}`, f.tip-27, f.hashes[f.tip-27]))
		}, ErrPublicTipHeight},
		{"different tip", func(f *publicRPCFixture) {
			f.data[ccNodes+"/blocks/tip"] = []byte(fmt.Sprintf(`{"height":%d,"hash":%q,"synced":true}`, f.tip, f.hashes[f.tip-1]))
		}, ErrPublicTipHash},
		{"malformed header", func(f *publicRPCFixture) {
			k := archivedHeader(f.tip)
			f.data[k] = []byte(strings.Replace(string(f.data[k]), "merkle_root", "other", 1))
		}, ErrInvalid},
		{"duplicate sync", func(f *publicRPCFixture) {
			k := ccNodes + "/blocks/tip"
			f.data[k] = []byte(strings.Replace(string(f.data[k]), "true", `true,"synced":true`, 1))
		}, ErrInvalid},
		{"explorer unavailable", func(f *publicRPCFixture) {
			f.publicFixture.target = ccNodes + "/blocks/tip"
			f.publicFixture.status = 525
		}, ErrUnavailable},
		{"RPC busy", func(f *publicRPCFixture) { f.fail = publicRPCInfoRequest; f.status = http.StatusServiceUnavailable }, ErrPublicBusy},
		{"tip limit", func(f *publicRPCFixture) { f.data[ccNodes+"/blocks/tip"] = make([]byte, headerLimit+1) }, ErrResponseLimit},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newArchiveFixture(t)
			tt.corrupt(f)
			if _, err := f.s.Position(t.Context()); !errors.Is(err, tt.want) {
				t.Fatal(err)
			}
			if _, err := f.s.HashAt(t.Context(), f.tip); !errors.Is(err, ErrUnavailable) {
				t.Fatal(err)
			}
		})
	}
}

func TestArchiveRejectsHistoricalDisagreementAndLostRecheck(t *testing.T) {
	for _, where := range []string{"historical", "recheck", "429", "partial", "cancelled"} {
		t.Run(where, func(t *testing.T) {
			f := newArchiveFixture(t)
			ctx := t.Context()
			if _, err := f.s.Position(ctx); err != nil {
				t.Fatal(err)
			}
			n := f.tip - 26
			if _, err := f.s.HashAt(ctx, n-1); err != nil {
				t.Fatal(err)
			}
			var err error
			want := ErrChainChanged
			switch where {
			case "historical":
				f.results[publicRPCHashRequest(n)] = publicRPCResponse(strconv.Quote(f.hashes[n-1]))
			case "recheck":
				if _, err := f.s.HashAt(ctx, n); err != nil {
					t.Fatal(err)
				}
				k := archivedHeader(n)
				f.data[k] = []byte(strings.Replace(string(f.data[k]), f.hashes[n], f.hashes[n-1], 1))
			case "429":
				f.fail = publicFullBlockRequest(f.hashes[n])
				f.status = http.StatusTooManyRequests
				want = ErrPublicRateLimit
			case "partial":
				k := publicFullBlockRequest(f.hashes[n])
				f.results[k] = strings.TrimSuffix(f.results[k], "}")
				want = ErrInvalid
			case "cancelled":
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				if _, err = f.s.ReadBlock(cancelled, n); !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				return
			}
			b, err := f.s.ReadBlock(ctx, n)
			if !errors.Is(err, want) || b.Hash != "" || len(b.Outputs) != 0 {
				t.Fatal(n, err)
			}
			if _, err = f.s.HashAt(ctx, f.tip); !errors.Is(err, ErrUnavailable) {
				t.Fatal(err)
			}
			if where == "429" {
				if _, err = f.s.Position(ctx); !errors.Is(err, ErrPublicPaused) {
					t.Fatal(err)
				}
			}
		})
	}
}
