package ltcsource

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"math"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
	"github.com/smisla-net/huetix/backend/gateway/btcsource"
)

const maxPublicLTCBlockWeight = 4_000_000

// Core GetBlockWeight serializes both terms with SERIALIZE_NO_MWEB.
// The public base payload also carries the final HogEx marker, and
// when there is no witness, a two-byte marker and flag.
const maxPublicLTCPayload = maxPublicLTCBlockWeight + 3

// The public source agrees on a header hash and its parent before it reads
// this base block. The response contains the canonical vtx through HogEx.
// It omits Litecoin Core's separate MWEB extension block.
func decodePublicBlock(ctx context.Context, raw []byte, height uint64, hash, previous string) (btcsource.Block, error) {
	var failed btcsource.Block
	if err := ctx.Err(); err != nil {
		return failed, err
	}
	if len(raw) > maxPublicLTCPayload {
		return failed, ErrResponseLimit
	}
	if height < mainnetMWEB || height > maxHeight || !validHash(hash) || !validHash(previous) ||
		hash == previous || hash == LitecoinGenesis || previous == LitecoinGenesis {
		return failed, ErrInvalid
	}

	r := bytes.NewReader(raw)
	var header wire.BlockHeader
	if header.Deserialize(r) != nil || header.Timestamp.Unix() <= 0 || header.BlockHash().String() != hash {
		return failed, ErrInvalid
	}
	if header.PrevBlock.String() != previous {
		return failed, ErrChainChanged
	}

	count, ok := publicCompactCount(r, 10, maxBaseTxs)
	if !ok || count < 2 {
		return failed, ErrInvalid
	}
	strippedSize := len(raw) - r.Len()
	block := btcsource.Block{Network: NetworkLitecoin, Height: height, Time: uint64(header.Timestamp.Unix()), Hash: hash, ParentHash: previous}
	hashes := make([]chainhash.Hash, 0, count)
	seen := make(map[chainhash.Hash]struct{}, count)
	for i := 0; i < count; i++ {
		if err := ctx.Err(); err != nil {
			return failed, err
		}
		coinbase, hogex := i == 0, i == count-1
		start := len(raw) - r.Len()
		frame, err := scanPublicTx(ctx, r, hogex)
		if err != nil {
			return failed, err
		}
		end := len(raw) - r.Len()
		baseSize := 8 + frame.vectorsEnd - frame.vectorsStart
		strippedSize += baseSize
		if strippedSize*3+len(raw) > maxPublicLTCPayload {
			return failed, ErrInvalid
		}

		base := raw[start:end]
		if len(base) != baseSize {
			base = make([]byte, 0, baseSize)
			base = append(base, raw[start:start+4]...)
			base = append(base, raw[frame.vectorsStart:frame.vectorsEnd]...)
			base = append(base, raw[end-4:end]...)
		}
		txReader := bytes.NewReader(base)
		var tx wire.MsgTx
		if tx.BtcDecode(txReader, 0, wire.BaseEncoding) != nil || txReader.Len() != 0 ||
			tx.SerializeSizeStripped() != baseSize || !validPublicInputs(&tx, height, coinbase, hogex) {
			return failed, ErrInvalid
		}
		if hogex {
			markerBytes := 3
			if raw[start+5] == 9 {
				markerBytes = 1
			}
			if strippedSize*3+len(raw)-markerBytes > maxPublicLTCBlockWeight || !validHogExCommitment(tx.TxOut[0].PkScript) {
				return failed, ErrInvalid
			}
		}

		id := tx.TxHash()
		if _, repeated := seen[id]; repeated {
			return failed, ErrInvalid
		}
		seen[id] = struct{}{}
		hashes = append(hashes, id)
		idText := id.String()
		var total uint64
		for j, out := range tx.TxOut {
			if out.Value < 0 || uint64(out.Value) > maxLitoshis-total {
				return failed, ErrInvalid
			}
			value := uint64(out.Value)
			total += value
			script := out.PkScript
			if coinbase || hogex || value == 0 || len(script) != 22 || script[0] != 0 || script[1] != 20 {
				continue
			}
			block.Outputs = append(block.Outputs, btcsource.Output{
				Outpoint:   btcsource.Outpoint{Network: NetworkLitecoin, TxID: idText, Vout: uint32(j)},
				TxPosition: uint32(i), ScriptPubKey: hex.EncodeToString(script), Satoshis: value,
			})
		}
	}
	if r.Len() != 0 || merkleRoot(hashes) != header.MerkleRoot {
		return failed, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return failed, err
	}
	return block, nil
}

type publicTxFrame struct {
	vectorsStart, vectorsEnd int
}

// The frame records the input and output vectors, excluding marker, flags,
// witnesses and the optional HogEx marker. Its bounds allow BtcDecode to read
// the base transaction without allocating memory for witness elements.
func scanPublicTx(ctx context.Context, r *bytes.Reader, hogex bool) (publicTxFrame, error) {
	var frame publicTxFrame
	if !skipPublicBytes(r, 4) {
		return frame, ErrInvalid
	}
	first, err := r.ReadByte()
	if err != nil {
		return frame, ErrInvalid
	}
	var flags byte
	if first == 0 {
		flags, err = r.ReadByte()
		if err != nil || (!hogex && flags != 1) || (hogex && flags != 8 && flags != 9) {
			return frame, ErrInvalid
		}
	} else if hogex || r.UnreadByte() != nil {
		return frame, ErrInvalid
	}

	frame.vectorsStart = int(r.Size()) - r.Len()
	inputs, ok := publicCompactCount(r, 41, maxBaseItems)
	if !ok || !hogex && inputs == 0 {
		return frame, ErrInvalid
	}
	for range inputs {
		if !skipPublicBytes(r, 36) || !skipPublicVector(r) || !skipPublicBytes(r, 4) {
			return frame, ErrInvalid
		}
	}
	outputs, ok := publicCompactCount(r, 9, maxBaseItems)
	if !ok || outputs == 0 {
		return frame, ErrInvalid
	}
	for range outputs {
		if !skipPublicBytes(r, 8) || !skipPublicVector(r) {
			return frame, ErrInvalid
		}
	}
	frame.vectorsEnd = int(r.Size()) - r.Len()
	if flags&1 != 0 {
		if err := skipPublicWitness(ctx, r, inputs); err != nil {
			return frame, err
		}
	}
	if hogex {
		marker, err := r.ReadByte()
		if err != nil || marker != 0 {
			return frame, ErrInvalid
		}
	}
	if !skipPublicBytes(r, 4) {
		return frame, ErrInvalid
	}
	return frame, nil
}

func skipPublicWitness(ctx context.Context, r *bytes.Reader, inputs int) error {
	var scratch [8]byte
	var hasWitness bool
	for range inputs {
		if err := ctx.Err(); err != nil {
			return err
		}
		count, err := wire.ReadVarIntBuf(r, 0, scratch[:])
		if err != nil || count > uint64(r.Len()) {
			return ErrInvalid
		}
		hasWitness = hasWitness || count != 0
		for i := range count {
			if i%4096 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			n, err := wire.ReadVarIntBuf(r, 0, scratch[:])
			if err != nil || n > uint64(r.Len()) || !skipPublicBytes(r, int(n)) {
				return ErrInvalid
			}
		}
	}
	if !hasWitness {
		return ErrInvalid
	}
	return nil
}

func publicCompactCount(r *bytes.Reader, minSize, limit int) (int, bool) {
	count, err := wire.ReadVarInt(r, 0)
	if err != nil || count > uint64(limit) || count > uint64(r.Len()/minSize) {
		return 0, false
	}
	return int(count), true
}

func skipPublicVector(r *bytes.Reader) bool {
	n, err := wire.ReadVarInt(r, 0)
	return err == nil && n <= uint64(r.Len()) && skipPublicBytes(r, int(n))
}

func skipPublicBytes(r *bytes.Reader, n int) bool {
	if n > r.Len() {
		return false
	}
	_, err := r.Seek(int64(n), io.SeekCurrent)
	return err == nil
}

func validPublicInputs(tx *wire.MsgTx, height uint64, coinbase, hogex bool) bool {
	if coinbase {
		if len(tx.TxIn) != 1 {
			return false
		}
		in := tx.TxIn[0]
		return in.PreviousOutPoint == (wire.OutPoint{Index: math.MaxUint32}) &&
			len(in.SignatureScript) <= 100 && hasPublicCoinbaseHeight(in.SignatureScript, height)
	}
	if len(tx.TxIn) == 0 {
		return hogex && height == mainnetMWEB
	}
	inputs := make(map[wire.OutPoint]struct{}, len(tx.TxIn))
	for _, in := range tx.TxIn {
		previous := in.PreviousOutPoint
		if previous.Hash == (chainhash.Hash{}) || previous.Index == math.MaxUint32 {
			return false
		}
		if _, repeated := inputs[previous]; repeated {
			return false
		}
		inputs[previous] = struct{}{}
	}
	return true
}

// BIP34 requires a minimally encoded nonnegative script number as the first
// coinbase item. The supported heights all use a direct push of 3 or 4 bytes.
func hasPublicCoinbaseHeight(script []byte, height uint64) bool {
	var encoded [5]byte
	n := 1
	for h := height; h != 0; h >>= 8 {
		encoded[n] = byte(h)
		n++
	}
	if encoded[n-1]&0x80 != 0 {
		n++
	}
	encoded[0] = byte(n - 1)
	return bytes.HasPrefix(script, encoded[:n])
}

func validHogExCommitment(script []byte) bool {
	var zeroHash chainhash.Hash
	return len(script) == 2+chainhash.HashSize && script[0] == 0x58 && script[1] == chainhash.HashSize &&
		!bytes.Equal(script[2:], zeroHash[:])
}
