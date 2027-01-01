package ltcsource

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
	"github.com/smisla-net/huetix/backend/gateway/btcsource"
)

func publicTestBlock(t *testing.T, height uint64, previous string) ([]byte, string) {
	t.Helper()
	return serializePublicTestBlock(t, previous, publicTestTransactions(t, height))
}

func publicTestTransactions(t *testing.T, height uint64) []*wire.MsgTx {
	t.Helper()
	script := append([]byte{0, 20}, bytes.Repeat([]byte{0x73}, 20)...)
	heightScript := []byte{3, byte(height), byte(height >> 8), byte(height >> 16)}
	if height >= 0x800000 {
		heightScript[0] = 4
		heightScript = append(heightScript, byte(height>>24))
	}
	coinbase := wire.NewMsgTx(2)
	coinbase.AddTxIn(wire.NewTxIn(&wire.OutPoint{Index: ^uint32(0)}, heightScript, nil))
	coinbase.AddTxOut(wire.NewTxOut(501, script))

	payment := wire.NewMsgTx(2)
	payment.AddTxIn(wire.NewTxIn(&wire.OutPoint{Hash: chainhash.Hash{1}, Index: 3}, nil, wire.TxWitness{[]byte{0x51}}))
	payment.AddTxOut(wire.NewTxOut(999, []byte{0x51}))
	payment.AddTxOut(wire.NewTxOut(501, script))
	payment.AddTxOut(wire.NewTxOut(0, script))

	hogex := wire.NewMsgTx(2)
	hogex.AddTxIn(wire.NewTxIn(&wire.OutPoint{Hash: chainhash.Hash{2}, Index: 0}, nil, nil))
	hogex.AddTxOut(wire.NewTxOut(2000, append([]byte{0x58, 0x20}, bytes.Repeat([]byte{0x96}, 32)...)))
	hogex.AddTxOut(wire.NewTxOut(501, script))
	return []*wire.MsgTx{coinbase, payment, hogex}
}

func serializePublicTestBlock(t *testing.T, parent string, txs []*wire.MsgTx) ([]byte, string) {
	t.Helper()
	previous, err := chainhash.NewHashFromStr(parent)
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	if err := wire.WriteVarInt(&body, 0, uint64(len(txs))); err != nil {
		t.Fatal(err)
	}
	hashes := make([]chainhash.Hash, 0, len(txs))
	for i, tx := range txs {
		hashes = append(hashes, tx.TxHash())
		var serialized bytes.Buffer
		if err := tx.Serialize(&serialized); err != nil {
			t.Fatal(err)
		}
		raw := serialized.Bytes()
		if i < len(txs)-1 {
			body.Write(raw)
			continue
		}
		body.Write(raw[:4])
		start := 4
		if tx.HasWitness() {
			body.Write([]byte{0, 9})
			start = 6
		} else {
			body.Write([]byte{0, 8})
		}
		body.Write(raw[start : len(raw)-4])
		body.WriteByte(0)
		body.Write(raw[len(raw)-4:])
	}
	header := wire.BlockHeader{Version: 0x20000000, PrevBlock: *previous, MerkleRoot: merkleRoot(hashes),
		Timestamp: time.Unix(1_770_000_000, 0).UTC(), Bits: 0x1e0ffff0, Nonce: 2}
	var block bytes.Buffer
	if err := header.Serialize(&block); err != nil {
		t.Fatal(err)
	}
	block.Write(body.Bytes())
	return block.Bytes(), header.BlockHash().String()
}

func TestArchiveBlockIsIndependentOfWallClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const height = 3_229_648
		parent := strings.Repeat("13", 32)
		raw, hash := publicTestBlock(t, height, parent)
		time.Sleep(2 * time.Second)
		again, id, _ := publicCoreTestFixture(t, height, parent, publicTestTransactions(t, height))
		if hash != id || !bytes.Equal(raw, again) {
			t.Fatal("raw block and Core fixture disagree across a clock tick")
		}
	})
}

func TestDecodePublicLitecoinBlock(t *testing.T) {
	previous := strings.Repeat("13", 32)
	for _, tt := range []struct {
		name     string
		height   uint64
		modifier func(*wire.MsgTx)
	}{
		{"ordinary HogEx", 3_229_648, func(*wire.MsgTx) {}},
		{"HogEx with witness", 3_229_648, func(tx *wire.MsgTx) { tx.TxIn[0].Witness = wire.TxWitness{[]byte{0x51}} }},
		{"activation HogEx with no inputs", mainnetMWEB, func(tx *wire.MsgTx) { tx.TxIn = nil }},
		{"height requiring sign padding", 0x800000, func(*wire.MsgTx) {}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			txs := publicTestTransactions(t, tt.height)
			tt.modifier(txs[2])
			raw, hash := serializePublicTestBlock(t, previous, txs)
			got, err := decodePublicBlock(t.Context(), raw, tt.height, hash, previous)
			if err != nil {
				t.Fatal(err)
			}
			want := btcsource.Output{
				Outpoint:   btcsource.Outpoint{Network: NetworkLitecoin, TxID: txs[1].TxHash().String(), Vout: 1},
				TxPosition: 1, ScriptPubKey: "0014" + strings.Repeat("73", 20), Satoshis: 501,
			}
			if got.Network != NetworkLitecoin || got.Height != tt.height || got.Hash != hash ||
				got.ParentHash != previous || got.Time == 0 || !reflect.DeepEqual(got.Outputs, []btcsource.Output{want}) {
				t.Fatalf("block projection = %+v, want exactly %+v", got, want)
			}
		})
	}
}

func TestDecodePublicLitecoinBlockWithManyWitnessElements(t *testing.T) {
	const height = 3_229_648
	previous := strings.Repeat("13", 32)
	txs := publicTestTransactions(t, height)
	payment := txs[1]
	payment.LockTime = 19
	payment.TxIn = nil

	// 1,536 inputs times 85 witness elements exceeds the previous 128,000
	// allocation cap. Each witness includes 84 stack items and a script.
	const inputs, items = 1536, 85
	witness := make(wire.TxWitness, items)
	const opDrop, opTrue = 0x75, 0x51
	witness[items-1] = append(bytes.Repeat([]byte{opDrop}, items-1), opTrue)
	for i := range inputs {
		outpoint := wire.OutPoint{Hash: chainhash.Hash{1}, Index: uint32(i)}
		payment.AddTxIn(wire.NewTxIn(&outpoint, nil, witness))
	}

	raw, hash := serializePublicTestBlock(t, previous, txs)
	block, err := decodePublicBlock(t.Context(), raw, height, hash, previous)
	if err != nil {
		t.Fatal(err)
	}
	if len(block.Outputs) != 1 || block.Outputs[0].Outpoint.TxID != payment.TxHash().String() ||
		block.Outputs[0].Outpoint.Vout != 1 || block.Outputs[0].Satoshis != 501 {
		t.Fatalf("block projection = %+v, want the ordinary payment with its base transaction ID", block)
	}
}

func TestDecodePublicLitecoinBlockRejectsMalformedFraming(t *testing.T) {
	const height = 3_229_648
	previous := strings.Repeat("13", 32)
	txs := publicTestTransactions(t, height)
	raw, hash := serializePublicTestBlock(t, previous, txs)
	coinbaseStart := wire.MaxBlockHeaderPayload + 1
	paymentStart := coinbaseStart + txs[0].SerializeSize()
	hogexStart := paymentStart + txs[1].SerializeSize()
	replaceWith := func(b []byte, at int, prefix ...byte) []byte {
		out := append([]byte{}, b[:at]...)
		out = append(out, prefix...)
		return append(out, b[at+1:]...)
	}
	for _, tt := range []struct {
		name   string
		mutate func([]byte) []byte
	}{
		{"trailing MWEB extension", func(b []byte) []byte { return append(b, 0) }},
		{"truncated locktime", func(b []byte) []byte { return b[:len(b)-1] }},
		{"noncanonical transaction count", func(b []byte) []byte {
			return replaceWith(b, wire.MaxBlockHeaderPayload, 0xfd, 3, 0)
		}},
		{"excessive transaction count", func(b []byte) []byte {
			return replaceWith(b, wire.MaxBlockHeaderPayload, 0xfe, 0xff, 0xff, 0xff, 0xff)
		}},
		{"noncanonical input count", func(b []byte) []byte { return replaceWith(b, paymentStart+6, 0xfd, 1, 0) }},
		{"excessive input count", func(b []byte) []byte {
			return replaceWith(b, paymentStart+6, 0xfe, 0xff, 0xff, 0xff, 0xff)
		}},
		{"excessive witness count", func(b []byte) []byte {
			// This fixture's single witness stack ends with one one-byte item, then locktime.
			return replaceWith(b, hogexStart-7, 0xfe, 0xff, 0xff, 0xff, 0xff)
		}},
		{"noncanonical witness element size", func(b []byte) []byte {
			return replaceWith(b, hogexStart-6, 0xfd, 1, 0)
		}},
		{"superfluous ordinary witness flag", func(b []byte) []byte {
			return append(append(b[:hogexStart-7], 0), b[hogexStart-4:]...)
		}},
		{"superfluous HogEx witness flag", func(b []byte) []byte {
			b[hogexStart+5] = 9
			return replaceWith(b, len(b)-5, 0, 0)
		}},
		{"HogEx flag on ordinary tx", func(b []byte) []byte { b[paymentStart+5] = 9; return b }},
		{"missing HogEx flag", func(b []byte) []byte { b[hogexStart+5] = 1; return b }},
		{"unknown HogEx flag", func(b []byte) []byte { b[hogexStart+5] = 0x0a; return b }},
		{"HogEx marker containing extension data", func(b []byte) []byte { b[len(b)-5] = 1; return b }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := decodePublicBlock(t.Context(), tt.mutate(bytes.Clone(raw)), height, hash, previous)
			if !errors.Is(err, ErrInvalid) || !reflect.DeepEqual(got, btcsource.Block{}) {
				t.Fatalf("received %+v / %v, want empty block / ErrInvalid", got, err)
			}
		})
	}
}

func TestDecodePublicLitecoinBlockRejectsInvalidCommitments(t *testing.T) {
	const height = 3_229_648
	previous := strings.Repeat("13", 32)
	for _, tt := range []struct {
		name   string
		mutate func([]*wire.MsgTx) []*wire.MsgTx
	}{
		{"wrong coinbase height", func(txs []*wire.MsgTx) []*wire.MsgTx { txs[0].TxIn[0].SignatureScript[1] ^= 1; return txs }},
		{"nonminimal coinbase height", func(txs []*wire.MsgTx) []*wire.MsgTx {
			script := append(txs[0].TxIn[0].SignatureScript, 0)
			script[0]++
			txs[0].TxIn[0].SignatureScript = script
			return txs
		}},
		{"wrong coinbase prevout", func(txs []*wire.MsgTx) []*wire.MsgTx { txs[0].TxIn[0].PreviousOutPoint.Index = 1; return txs }},
		{"null regular input", func(txs []*wire.MsgTx) []*wire.MsgTx {
			txs[1].TxIn[0].PreviousOutPoint = wire.OutPoint{Index: ^uint32(0)}
			return txs
		}},
		{"duplicate inputs", func(txs []*wire.MsgTx) []*wire.MsgTx { txs[1].TxIn = append(txs[1].TxIn, txs[1].TxIn[0]); return txs }},
		{"duplicate txid", func(txs []*wire.MsgTx) []*wire.MsgTx { return []*wire.MsgTx{txs[0], txs[1], txs[1], txs[2]} }},
		{"negative amount", func(txs []*wire.MsgTx) []*wire.MsgTx { txs[1].TxOut[0].Value = -1; return txs }},
		{"out of range amount", func(txs []*wire.MsgTx) []*wire.MsgTx { txs[1].TxOut[0].Value = maxLitoshis + 1; return txs }},
		{"out of range total", func(txs []*wire.MsgTx) []*wire.MsgTx { txs[1].TxOut[0].Value = maxLitoshis; return txs }},
		{"empty HogEx after activation", func(txs []*wire.MsgTx) []*wire.MsgTx { txs[2].TxIn = nil; return txs }},
		{"missing HogEx commitment", func(txs []*wire.MsgTx) []*wire.MsgTx { txs[2].TxOut = txs[2].TxOut[1:]; return txs }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			raw, hash := serializePublicTestBlock(t, previous, tt.mutate(publicTestTransactions(t, height)))
			got, err := decodePublicBlock(t.Context(), raw, height, hash, previous)
			if !errors.Is(err, ErrInvalid) || !reflect.DeepEqual(got, btcsource.Block{}) {
				t.Fatalf("received %+v / %v, want empty block / ErrInvalid", got, err)
			}
		})
	}
}

func TestDecodePublicLitecoinBlockAnchorsAndBounds(t *testing.T) {
	const height = 3_229_648
	previous := strings.Repeat("13", 32)
	raw, hash := publicTestBlock(t, height, previous)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	wrongMerkle := bytes.Clone(raw)
	wrongMerkle[36] ^= 1
	wrongMerkleHash := chainhash.DoubleHashH(wrongMerkle[:wire.MaxBlockHeaderPayload])
	for _, tt := range []struct {
		name     string
		ctx      context.Context
		body     []byte
		height   uint64
		hash     string
		previous string
		want     error
	}{
		{"wrong header hash", t.Context(), raw, height, strings.Repeat("77", 32), previous, ErrInvalid},
		{"wrong parent", t.Context(), raw, height, hash, strings.Repeat("77", 32), ErrChainChanged},
		{"wrong Merkle root under matching header hash", t.Context(), wrongMerkle, height, wrongMerkleHash.String(), previous, ErrInvalid},
		{"height below MWEB", t.Context(), raw, mainnetMWEB - 1, hash, previous, ErrInvalid},
		{"oversized body", t.Context(), make([]byte, maxPublicLTCPayload+1), height, hash, previous, ErrResponseLimit},
		{"canceled", ctx, raw, height, hash, previous, context.Canceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := decodePublicBlock(tt.ctx, tt.body, tt.height, tt.hash, tt.previous)
			if !errors.Is(err, tt.want) || !reflect.DeepEqual(got, btcsource.Block{}) {
				t.Fatalf("received %+v / %v, want empty block / %v", got, err, tt.want)
			}
		})
	}
}

// Canonical block weight excludes the empty MWEB pointer and excludes the
// entire marker+flag pair only if no witness would otherwise be present.
func TestPublicLitecoinWeightBoundary(t *testing.T) {
	const height = 3_229_648
	previous := strings.Repeat("23", 32)
	for _, witness := range []bool{false, true} {
		txs := publicTestTransactions(t, height)
		if witness {
			txs[2].TxIn[0].Witness = wire.TxWitness{[]byte{1}}
		}
		// Include one large witness vector. Its CompactSize takes five bytes.
		txs[1].TxIn[0].Witness = wire.TxWitness{make([]byte, 70000)}
		size := 4 * (wire.MaxBlockHeaderPayload + 1)
		for _, tx := range txs {
			size += 3*tx.SerializeSizeStripped() + tx.SerializeSize()
		}
		target := 70000 + maxPublicLTCBlockWeight - size
		for _, delta := range []int{0, 1} {
			txs[1].TxIn[0].Witness = wire.TxWitness{make([]byte, target+delta)}
			raw, hash := serializePublicTestBlock(t, previous, txs)
			b, err := decodePublicBlock(t.Context(), raw, height, hash, previous)
			if (delta == 0 && (err != nil || len(b.Outputs) != 1)) || (delta != 0 && (err == nil || len(b.Outputs) != 0)) {
				t.Fatal("weight boundary", witness, delta, err)
			}
		}
	}
}
