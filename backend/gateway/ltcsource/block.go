package ltcsource

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
	"github.com/smisla-net/huetix/backend/gateway/btcsource"
)

const (
	maxBaseTxs   = 32_000
	maxBaseItems = 128_000
	maxTxHex     = 8 << 20
	maxLitoshis  = 84_000_000 * 100_000_000
	// Activated MWEB blocks always contain the extension and the last
	// transaction marker. Regtest activation depends on node arguments.
	mainnetMWEB = 2_265_984
)

func parsePosition(raw []byte, profile chainProfile) (btcsource.Position, error) {
	obj, valid := readObject(raw, 32)
	if !valid {
		return btcsource.Position{}, ErrInvalid
	}
	if readString(obj["chain"]) != profile.chain {
		return btcsource.Position{}, ErrWrongChain
	}
	height, heightOK := readUint32(obj["blocks"])
	headers, headersOK := readUint32(obj["headers"])
	hash := readString(obj["bestblockhash"])
	ibd, ibdOK := readBool(obj["initialblockdownload"])
	pruned, prunedOK := readBool(obj["pruned"])
	if !heightOK || !headersOK || height > headers || headers > maxHeight || !ibdOK || !prunedOK || !validHash(hash) ||
		(height == 0) != (hash == profile.genesis) {
		return btcsource.Position{}, ErrInvalid
	}
	var prune uint32
	if value, exists := obj["pruneheight"]; exists != pruned {
		return btcsource.Position{}, ErrInvalid
	} else if pruned {
		var ok bool
		prune, ok = readUint32(value)
		if !ok || prune > height {
			return btcsource.Position{}, ErrInvalid
		}
	}
	return btcsource.Position{Network: profile.network, TipHeight: uint64(height), HeaderHeight: uint64(headers),
		TipHash: hash, InitialDownload: ibd, Pruned: pruned, PruneHeight: uint64(prune)}, nil
}

// Core's block JSON exposes canonical vtx separately from the extension block.
// Its last canonical transaction has a HogEx marker when MWEB is enabled.
// See v0.21.5.8 src/rpc/blockchain.cpp, src/mweb/mweb_node.cpp and
// src/primitives/transaction.h. Core validates consensus and the active chain.
func parseBlock(ctx context.Context, raw []byte, height uint64, expected string, profile chainProfile) (btcsource.Block, error) {
	failed := btcsource.Block{}
	top, ok := readObject(raw, 48)
	if !ok || readString(top["hash"]) != expected || !validHash(expected) {
		return failed, ErrInvalid
	}
	h, ok := readUint32(top["height"])
	conf, confirmed := readUint32(top["confirmations"])
	parent, hasParent := top["previousblockhash"]
	parentHash := readString(parent)
	if !ok || uint64(h) != height || !confirmed || conf == 0 || hasParent != (height > 0) ||
		(height == 0) != (expected == profile.genesis) ||
		(height > 0 && (!validHash(parentHash) || parentHash == expected || (height == 1) != (parentHash == profile.genesis))) {
		return failed, ErrInvalid
	}
	header, ok := parseHeader(top, parentHash)
	if !ok || header.BlockHash().String() != expected {
		return failed, ErrInvalid
	}

	txs, ok := readArray(top["tx"], maxBaseTxs)
	count, countOK := readUint32(top["nTx"])
	if !ok || !countOK || count == 0 || uint32(len(txs)) != count {
		return failed, ErrInvalid
	}

	ext, hasMWEB := top["mweb"]
	var extensionHash string
	if profile.network == NetworkLitecoin && hasMWEB != (height >= mainnetMWEB) {
		return failed, ErrInvalid
	}
	if hasMWEB {
		info, ok := readObject(ext, 32)
		extHeight, gotHeight := readUint32(info["height"])
		extensionHash = readString(info["hash"])
		if !ok || !gotHeight || extHeight != h || !validHash(extensionHash) || height == 0 || len(txs) < 2 {
			return failed, ErrInvalid
		}
	}

	block := btcsource.Block{Network: profile.network, Height: height, Time: uint64(header.Timestamp.Unix()), Hash: expected, ParentHash: parentHash}
	seen := make(map[chainhash.Hash]struct{}, len(txs))
	hashes := make([]chainhash.Hash, 0, len(txs))
	for txIndex, raw := range txs {
		if err := ctx.Err(); err != nil {
			return failed, err
		}
		coinbase := txIndex == 0
		hogex := hasMWEB && txIndex == len(txs)-1
		tx, txJSON, ok := parseTx(raw, coinbase, hogex)
		if !ok || hogex && (len(tx.TxOut) == 0 || hex.EncodeToString(tx.TxOut[0].PkScript) != "5820"+extensionHash) {
			return failed, ErrInvalid
		}
		hash := tx.TxHash()
		if _, duplicate := seen[hash]; duplicate {
			return failed, ErrInvalid
		}
		seen[hash] = struct{}{}
		hashes = append(hashes, hash)
		if !readOutputs(&block, tx, txJSON, hash.String(), txIndex, coinbase || hogex) {
			return failed, ErrInvalid
		}
	}
	if root := merkleRoot(hashes); root != header.MerkleRoot {
		return failed, ErrInvalid
	}
	return block, nil
}

func parseHeader(top map[string]json.RawMessage, parent string) (wire.BlockHeader, bool) {
	var header wire.BlockHeader
	stamp, timeOK := readUint32(top["time"])
	nonce, nonceOK := readUint32(top["nonce"])
	version, errVersion := strconv.ParseInt(string(top["version"]), 10, 32)
	bitsText := readString(top["bits"])
	bits, errBits := strconv.ParseUint(bitsText, 16, 32)
	rootText := readString(top["merkleroot"])
	if !timeOK || stamp == 0 || !nonceOK || errVersion != nil || errBits != nil || len(bitsText) != 8 ||
		!hexText(bitsText, 8, false) || !validHash(rootText) {
		return header, false
	}
	root, err := chainhash.NewHashFromStr(rootText)
	if err != nil {
		return header, false
	}
	if parent != "" {
		h, err := chainhash.NewHashFromStr(parent)
		if err != nil {
			return header, false
		}
		header.PrevBlock = *h
	}
	header.MerkleRoot = *root
	header.Timestamp = time.Unix(int64(stamp), 0)
	header.Nonce = nonce
	header.Bits = uint32(bits)
	header.Version = int32(version)
	return header, true
}

func parseTx(raw json.RawMessage, coinbase, hogex bool) (wire.MsgTx, map[string]json.RawMessage, bool) {
	var tx wire.MsgTx
	obj, ok := readObject(raw, 32)
	id := readString(obj["txid"])
	encoded := readString(obj["hex"])
	_, kernels := obj["vkern"]
	if !ok || !validHash(id) || !hexText(encoded, maxTxHex, false) || kernels {
		return tx, nil, false
	}
	b, err := hex.DecodeString(encoded)
	if err != nil || len(b) < 10 {
		return tx, nil, false
	}
	originalFlags := b[5]
	b, ok = stripHogExMarker(b, hogex)
	if !ok {
		return tx, nil, false
	}

	r := bytes.NewReader(b)
	encoding := wire.WitnessEncoding
	if hogex && originalFlags == 8 {
		// The first integrating transaction can have zero transparent inputs.
		encoding = wire.BaseEncoding
	}
	if tx.BtcDecode(r, 0, encoding) != nil || r.Len() != 0 || tx.SerializeSize() != len(b) || tx.TxHash().String() != id {
		return tx, nil, false
	}
	vins, ok := readArray(obj["vin"], maxBaseItems)
	if !ok || !hogex && len(vins) == 0 || len(vins) != len(tx.TxIn) || coinbase && len(vins) != 1 {
		return tx, nil, false
	}
	for i, entry := range vins {
		row, ok := readObject(entry, 16)
		input := tx.TxIn[i]
		value, hasCoinbase := row["coinbase"]
		prev := input.PreviousOutPoint
		isNull := prev.Hash == (chainhash.Hash{}) && prev.Index == ^uint32(0)
		if !ok || string(row["ismweb"]) != "false" || hasCoinbase != coinbase || isNull != coinbase {
			return tx, nil, false
		}
		if coinbase {
			if readString(value) != hex.EncodeToString(input.SignatureScript) {
				return tx, nil, false
			}
		} else {
			vout, indexOK := readUint32(row["vout"])
			if !indexOK || vout == ^uint32(0) || vout != prev.Index || readString(row["txid"]) != prev.Hash.String() ||
				prev.Hash == (chainhash.Hash{}) {
				return tx, nil, false
			}
		}
	}
	return tx, obj, true
}

// CTransaction serializes an empty optional MWEB transaction after the witness
// stacks for HogEx. That marker is not part of the canonical txid. Strip it and
// use the ordinary wire decoder to validate the remainder, including locktime.
func stripHogExMarker(raw []byte, hogex bool) ([]byte, bool) {
	if raw[4] != 0 {
		return raw, !hogex
	}
	flags := raw[5]
	if !hogex {
		return raw, flags == 1
	}
	if flags != 8 && flags != 9 || raw[len(raw)-5] != 0 {
		return nil, false
	}
	plain := make([]byte, 0, len(raw)-1)
	plain = append(plain, raw[:4]...)
	if flags == 9 {
		plain = append(plain, 0, 1)
	}
	plain = append(plain, raw[6:len(raw)-5]...)
	plain = append(plain, raw[len(raw)-4:]...)
	return plain, true
}

func readOutputs(block *btcsource.Block, tx wire.MsgTx, obj map[string]json.RawMessage, id string, txIndex int, excluded bool) bool {
	rows, ok := readArray(obj["vout"], maxBaseItems)
	if !ok || len(rows) == 0 || len(rows) != len(tx.TxOut) {
		return false
	}
	var total uint64
	for i, entry := range rows {
		row, ok := readObject(entry, 12)
		index, indexOK := readUint32(row["n"])
		amount, amountOK := readLitoshis(row["value"])
		script, scriptOK := readObject(row["scriptPubKey"], 16)
		spk, hexOK := readStrictString(script["hex"])
		output := tx.TxOut[i]
		if !ok || string(row["ismweb"]) != "false" || !indexOK || index != uint32(i) || !amountOK || !scriptOK || !hexOK ||
			output.Value < 0 || uint64(output.Value) != amount || spk != hex.EncodeToString(output.PkScript) || amount > maxLitoshis-total {
			return false
		}
		total += amount
		if excluded || amount == 0 || len(spk) != 44 || !strings.HasPrefix(spk, "0014") {
			continue
		}
		block.Outputs = append(block.Outputs, btcsource.Output{Outpoint: btcsource.Outpoint{Network: block.Network, TxID: id, Vout: index},
			TxPosition: uint32(txIndex), ScriptPubKey: spk, Satoshis: amount})
	}
	return true
}

func merkleRoot(ids []chainhash.Hash) chainhash.Hash {
	for len(ids) > 1 {
		for i := 0; i < len(ids); i += 2 {
			j := min(i+1, len(ids)-1)
			var bytes [64]byte
			copy(bytes[:32], ids[i][:])
			copy(bytes[32:], ids[j][:])
			ids[i/2] = chainhash.DoubleHashH(bytes[:])
		}
		ids = ids[:(len(ids)+1)/2]
	}
	return ids[0]
}

func readBool(raw json.RawMessage) (truth, valid bool) {
	switch string(raw) {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}
