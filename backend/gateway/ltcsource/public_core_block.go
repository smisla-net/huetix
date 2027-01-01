package ltcsource

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"slices"

	"github.com/btcsuite/btcd/wire"
	"github.com/smisla-net/huetix/backend/gateway/btcsource"
)

// decodePublicCoreBlock checks the active mainnet block against independently
// obtained hash and parent anchors. Core's verbose JSON includes MWEB data,
// but the canonical vtx and serialized header suffice for the public reader.
func decodePublicCoreBlock(ctx context.Context, result json.RawMessage, height uint64, hash, previous string) (btcsource.Block, error) {
	var failed btcsource.Block
	if err := ctx.Err(); err != nil {
		return failed, err
	}
	if len(result) > maxResponse {
		return failed, ErrResponseLimit
	}
	if height < mainnetMWEB || height > maxHeight || !validHash(hash) || !validHash(previous) ||
		hash == previous || hash == LitecoinGenesis || previous == LitecoinGenesis {
		return failed, ErrInvalid
	}

	top, ok := readObject(result, 48)
	h, heightOK := readUint32(top["height"])
	confirmations, confirmationsOK := readUint32(top["confirmations"])
	parent := readString(top["previousblockhash"])
	if !ok || !heightOK || uint64(h) != height || !confirmationsOK || confirmations == 0 ||
		readString(top["hash"]) != hash || !validHash(parent) || parent == hash || parent == LitecoinGenesis {
		return failed, ErrInvalid
	}
	header, ok := parseHeader(top, parent)
	if !ok || header.BlockHash().String() != hash {
		return failed, ErrInvalid
	}
	if parent != previous {
		return failed, ErrChainChanged
	}
	ext, ok := readObject(top["mweb"], 32)
	extHeight, extHeightOK := readUint32(ext["height"])
	extensionHash := readString(ext["hash"])
	count, countOK := readUint32(top["nTx"])
	if !ok || !extHeightOK || extHeight != h || !validHash(extensionHash) || !countOK || count < 2 || count > maxBaseTxs {
		return failed, ErrInvalid
	}
	if err := checkPublicCoreJSONKeys(ctx, result); err != nil {
		return failed, err
	}

	var prefix bytes.Buffer
	if header.Serialize(&prefix) != nil || wire.WriteVarInt(&prefix, 0, uint64(count)) != nil {
		return failed, ErrInvalid
	}
	payload := prefix.Bytes()
	txs := json.NewDecoder(bytes.NewReader(top["tx"]))
	if token, err := txs.Token(); err != nil || token != json.Delim('[') {
		return failed, ErrInvalid
	}
	for i := uint32(0); i < count; i++ {
		if err := ctx.Err(); err != nil {
			return failed, err
		}
		var entry json.RawMessage
		if txs.Decode(&entry) != nil {
			return failed, ErrInvalid
		}
		obj, ok := readObject(entry, 32)
		id := readString(obj["txid"])
		encoded := readString(obj["hex"])
		_, hasKernels := obj["vkern"]
		if !ok || !validHash(id) || !hexText(encoded, maxTxHex, false) || hasKernels {
			return failed, ErrInvalid
		}
		n := hex.DecodedLen(len(encoded))
		if n > maxPublicLTCPayload-len(payload) {
			return failed, ErrResponseLimit
		}
		start := len(payload)
		payload = slices.Grow(payload, n)[:start+n]
		txBytes := payload[start:]
		if _, err := hex.Decode(txBytes, []byte(encoded)); err != nil {
			return failed, ErrInvalid
		}
		hogex := i == count-1
		if err := checkPublicCoreTx(ctx, txBytes, obj, id, extensionHash, i == 0, hogex); err != nil {
			return failed, err
		}
	}
	if token, err := txs.Token(); err != nil || token != json.Delim(']') {
		return failed, ErrInvalid
	}
	if _, err := txs.Token(); err != io.EOF {
		return failed, ErrInvalid
	}
	return decodePublicBlock(ctx, payload, height, hash, previous)
}

func checkPublicCoreTx(ctx context.Context, raw []byte, obj map[string]json.RawMessage, id, extensionHash string, coinbase, hogex bool) error {
	r := bytes.NewReader(raw)
	frame, err := scanPublicTx(ctx, r, hogex)
	if err != nil {
		return err
	}
	if r.Len() != 0 {
		return ErrInvalid
	}

	// Read the same base transaction as decodePublicBlock. The scan validates
	// witness framing without asking wire to allocate the witness elements.
	base := raw
	baseSize := 8 + frame.vectorsEnd - frame.vectorsStart
	if len(raw) != baseSize {
		base = make([]byte, 0, baseSize)
		base = append(base, raw[:4]...)
		base = append(base, raw[frame.vectorsStart:frame.vectorsEnd]...)
		base = append(base, raw[len(raw)-4:]...)
	}
	r.Reset(base)
	var tx wire.MsgTx
	if tx.BtcDecode(r, 0, wire.BaseEncoding) != nil || r.Len() != 0 ||
		tx.SerializeSizeStripped() != len(base) || tx.TxHash().String() != id {
		return ErrInvalid
	}
	if hogex {
		script := tx.TxOut[0].PkScript
		if !validHogExCommitment(script) || hex.EncodeToString(script[2:]) != extensionHash {
			return ErrInvalid
		}
	}

	vins, ok := readArray(obj["vin"], maxBaseItems)
	if !ok || len(vins) != len(tx.TxIn) {
		return ErrInvalid
	}
	for i, entry := range vins {
		if err := ctx.Err(); err != nil {
			return err
		}
		row, ok := readObject(entry, 16)
		value, hasCoinbase := row["coinbase"]
		if !ok || string(row["ismweb"]) != "false" || hasCoinbase != coinbase {
			return ErrInvalid
		}
		input := tx.TxIn[i]
		if coinbase {
			if readString(value) != hex.EncodeToString(input.SignatureScript) {
				return ErrInvalid
			}
		} else {
			prev := input.PreviousOutPoint
			vout, ok := readUint32(row["vout"])
			if !ok || vout != prev.Index || readString(row["txid"]) != prev.Hash.String() {
				return ErrInvalid
			}
		}
	}
	var checked btcsource.Block
	if !readOutputs(&checked, tx, obj, id, 0, true) {
		return ErrInvalid
	}
	return nil
}

// Even auxiliary Core fields cannot have ambiguous JSON object keys. Core's
// verbose schema has shallow nesting, including scripts and the extension.
func checkPublicCoreJSONKeys(ctx context.Context, result json.RawMessage) error {
	d := json.NewDecoder(bytes.NewReader(result))
	d.UseNumber()
	return visitPublicCoreJSON(ctx, d, 0)
}

func visitPublicCoreJSON(ctx context.Context, d *json.Decoder, depth int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	const maxDepth = 32
	if depth > maxDepth {
		return ErrInvalid
	}
	token, err := d.Token()
	if err != nil {
		return ErrInvalid
	}
	switch token {
	case json.Delim('['):
		for d.More() {
			if err := visitPublicCoreJSON(ctx, d, depth+1); err != nil {
				return err
			}
		}
	case json.Delim('{'):
		keys := make(map[string]struct{})
		for d.More() {
			token, err := d.Token()
			key, ok := token.(string)
			if err != nil || !ok || len(key) == 0 || len(key) > 80 || len(keys) >= 64 {
				return ErrInvalid
			}
			if _, repeated := keys[key]; repeated {
				return ErrInvalid
			}
			keys[key] = struct{}{}
			if err := visitPublicCoreJSON(ctx, d, depth+1); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	if _, err := d.Token(); err != nil {
		return ErrInvalid
	}
	return nil
}
