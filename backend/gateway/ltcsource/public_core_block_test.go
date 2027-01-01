package ltcsource

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/btcsuite/btcd/wire"
	"github.com/smisla-net/huetix/backend/gateway/btcsource"
)

func publicCoreTestFixture(t *testing.T, height uint64, parent string, txs []*wire.MsgTx) ([]byte, string, map[string]any) {
	t.Helper()
	raw, hash := serializePublicTestBlock(t, parent, txs)
	r := bytes.NewReader(raw)
	var header wire.BlockHeader
	if err := header.Deserialize(r); err != nil {
		t.Fatal(err)
	}
	if _, err := wire.ReadVarInt(r, 0); err != nil {
		t.Fatal(err)
	}
	offset := len(raw) - r.Len()
	rows := make([]map[string]any, 0, len(txs))
	for i, tx := range txs {
		row := makeFixtureTx(t, tx, i == 0, false)
		end := offset + tx.SerializeSize()
		if i == len(txs)-1 {
			end = len(raw)
		}
		row["hex"] = hex.EncodeToString(raw[offset:end])
		rows = append(rows, row)
		offset = end
	}
	return raw, hash, map[string]any{
		"height": height, "confirmations": 6, "previousblockhash": parent, "hash": hash,
		"version": header.Version, "bits": fmt.Sprintf("%08x", header.Bits), "nonce": header.Nonce,
		"time": header.Timestamp.Unix(), "merkleroot": header.MerkleRoot.String(), "nTx": len(rows), "tx": rows,
		"mweb": map[string]any{"height": height, "hash": strings.Repeat("96", 32)},
	}
}

func marshalPublicCoreFixture(t *testing.T, fixture map[string]any) []byte {
	t.Helper()
	body, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestDecodePublicCoreBlockMatchesPublicProjection(t *testing.T) {
	parent := strings.Repeat("13", 32)
	for _, tt := range []struct {
		name   string
		height uint64
		edit   func(*wire.MsgTx)
	}{
		{"ordinary HogEx", 3_229_648, func(*wire.MsgTx) {}},
		{"HogEx with witness", 3_229_648, func(tx *wire.MsgTx) {
			tx.TxIn[0].Witness = wire.TxWitness{[]byte{0x51}}
		}},
		{"activation HogEx", mainnetMWEB, func(tx *wire.MsgTx) { tx.TxIn = nil }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			txs := publicTestTransactions(t, tt.height)
			tt.edit(txs[2])
			raw, hash, fixture := publicCoreTestFixture(t, tt.height, parent, txs)
			want, err := decodePublicBlock(t.Context(), raw, tt.height, hash, parent)
			if err != nil || len(want.Outputs) != 1 || want.Outputs[0].Satoshis != 501 {
				t.Fatalf("raw fixture: %+v / %v", want, err)
			}
			body := marshalPublicCoreFixture(t, fixture)
			got, err := decodePublicCoreBlock(t.Context(), body, tt.height, hash, parent)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("public Core = %+v / %v, want %+v", got, err, want)
			}
			legacy, err := parseBlock(t.Context(), body, tt.height, hash, chainProfile{NetworkLitecoin, "main", LitecoinGenesis})
			if err != nil || !reflect.DeepEqual(got, legacy) {
				t.Fatalf("configured Core = %+v / %v, want %+v", legacy, err, got)
			}
		})
	}
}

func TestDecodePublicCoreBlockRejectsInvalidData(t *testing.T) {
	const height = 3_229_648
	parent := strings.Repeat("13", 32)
	for _, tt := range []struct {
		name string
		edit func(map[string]any)
	}{
		{"wrong height", func(b map[string]any) { b["height"] = height + 1 }},
		{"not confirmed", func(b map[string]any) { b["confirmations"] = 0 }},
		{"wrong header", func(b map[string]any) { b["nonce"] = 9 }},
		{"missing extension", func(b map[string]any) { delete(b, "mweb") }},
		{"wrong extension height", func(b map[string]any) { b["mweb"].(map[string]any)["height"] = height - 1 }},
		{"wrong extension hash", func(b map[string]any) { b["mweb"].(map[string]any)["hash"] = strings.Repeat("11", 32) }},
		{"missing tx array", func(b map[string]any) { delete(b, "tx") }},
		{"null tx array", func(b map[string]any) { b["tx"] = nil }},
		{"excessive count", func(b map[string]any) { b["nTx"] = maxBaseTxs + 1 }},
		{"fewer entries than declared", func(b map[string]any) { b["tx"] = b["tx"].([]map[string]any)[:2] }},
		{"more entries than declared", func(b map[string]any) { b["nTx"] = 2 }},
		{"missing payment and adjusted count", func(b map[string]any) {
			rows := b["tx"].([]map[string]any)
			b["tx"], b["nTx"] = []map[string]any{rows[0], rows[2]}, 2
		}},
		{"wrong transaction order", func(b map[string]any) {
			rows := b["tx"].([]map[string]any)
			rows[0], rows[1] = rows[1], rows[0]
		}},
		{"wrong txid", func(b map[string]any) { b["tx"].([]map[string]any)[1]["txid"] = strings.Repeat("31", 32) }},
		{"kernel metadata on ordinary transaction", func(b map[string]any) { b["tx"].([]map[string]any)[1]["vkern"] = nil }},
		{"missing transaction hex", func(b map[string]any) { delete(b["tx"].([]map[string]any)[1], "hex") }},
		{"trailing transaction byte", func(b map[string]any) {
			row := b["tx"].([]map[string]any)[1]
			row["hex"] = row["hex"].(string) + "00"
		}},
		{"truncated transaction", func(b map[string]any) {
			row := b["tx"].([]map[string]any)[1]
			h := row["hex"].(string)
			row["hex"] = h[:len(h)-2]
		}},
		{"HogEx without marker", func(b map[string]any) {
			row := b["tx"].([]map[string]any)[2]
			h := row["hex"].(string)
			row["hex"] = h[:10] + "01" + h[12:]
		}},
		{"wrong input prevout", func(b map[string]any) {
			b["tx"].([]map[string]any)[1]["vin"].([]any)[0].(map[string]any)["vout"] = 19
		}},
		{"missing output", func(b map[string]any) {
			row := b["tx"].([]map[string]any)[1]
			row["vout"] = row["vout"].([]any)[:1]
		}},
		{"wrong output amount", func(b map[string]any) {
			b["tx"].([]map[string]any)[1]["vout"].([]any)[1].(map[string]any)["value"] = json.Number("0.00000502")
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, hash, fixture := publicCoreTestFixture(t, height, parent, publicTestTransactions(t, height))
			tt.edit(fixture)
			got, err := decodePublicCoreBlock(t.Context(), marshalPublicCoreFixture(t, fixture), height, hash, parent)
			if !errors.Is(err, ErrInvalid) || !reflect.DeepEqual(got, btcsource.Block{}) {
				t.Fatalf("received %+v / %v, want empty block / ErrInvalid", got, err)
			}
		})
	}
}

func TestDecodePublicCoreBlockRejectsAmbiguousOrOversizedResult(t *testing.T) {
	const height = 3_229_648
	parent := strings.Repeat("13", 32)
	_, hash, fixture := publicCoreTestFixture(t, height, parent, publicTestTransactions(t, height))
	valid := marshalPublicCoreFixture(t, fixture)
	replace := func(old, new string) []byte {
		t.Helper()
		body := bytes.Replace(valid, []byte(old), []byte(new), 1)
		if bytes.Equal(valid, body) {
			t.Fatalf("fixture missing %q", old)
		}
		return body
	}
	var oversizedFields strings.Builder
	for i := range 64 {
		fmt.Fprintf(&oversizedFields, `"k%d":0,`, i)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	fixture["tx"].([]map[string]any)[0]["hex"] = strings.Repeat("00", maxPublicLTCPayload)
	for _, tt := range []struct {
		name   string
		ctx    context.Context
		parent string
		body   []byte
		want   error
	}{
		{"oversized nested object", t.Context(), parent, append([]byte(`{"metadata":{`+oversizedFields.String()+`"extra":0},`), valid[1:]...), ErrInvalid},
		{"duplicate top-level key", t.Context(), parent, append([]byte(`{"height":0,`), valid[1:]...), ErrInvalid},
		{"duplicate transaction key", t.Context(), parent, replace(`"tx":[{"hex":`, `"tx":[{"hex":"","hex":`), ErrInvalid},
		{"duplicate extension key", t.Context(), parent, replace(`"mweb":{"hash":`, `"mweb":{"hash":"","hash":`), ErrInvalid},
		{"duplicate auxiliary key", t.Context(), parent, replace(`"mweb":{"hash":`, `"mweb":{"meta":{"x":0,"x":1},"hash":`), ErrInvalid},
		{"trailing JSON value", t.Context(), parent, append(bytes.Clone(valid), ' ', '0'), ErrInvalid},
		{"wrong parent", t.Context(), strings.Repeat("31", 32), valid, ErrChainChanged},
		{"canceled", ctx, parent, valid, context.Canceled},
		{"oversized response", t.Context(), parent, make([]byte, maxResponse+1), ErrResponseLimit},
		{"oversized reconstructed payload", t.Context(), parent, marshalPublicCoreFixture(t, fixture), ErrResponseLimit},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := decodePublicCoreBlock(tt.ctx, tt.body, height, hash, tt.parent)
			if !errors.Is(err, tt.want) || !reflect.DeepEqual(got, btcsource.Block{}) {
				t.Fatalf("received %+v / %v, want empty block / %v", got, err, tt.want)
			}
		})
	}
}

func TestDecodePublicCoreBlockRetainsBIP34Check(t *testing.T) {
	const height = 3_229_648
	parent := strings.Repeat("13", 32)
	txs := publicTestTransactions(t, height)
	txs[0].TxIn[0].SignatureScript[1] ^= 1
	_, hash, fixture := publicCoreTestFixture(t, height, parent, txs)
	// Legacy Core metadata is internally consistent. The public check still
	// requires the independent height in the actual coinbase bytes.
	got, err := decodePublicCoreBlock(t.Context(), marshalPublicCoreFixture(t, fixture), height, hash, parent)
	if !errors.Is(err, ErrInvalid) || !reflect.DeepEqual(got, btcsource.Block{}) {
		t.Fatalf("received %+v / %v, want empty block / ErrInvalid", got, err)
	}
}
