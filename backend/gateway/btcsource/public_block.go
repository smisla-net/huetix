package btcsource

import (
	"bytes"
	"context"
	"encoding/hex"
	"math"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
)

func decodePublicBlock(ctx context.Context, raw []byte, height uint64, hash, previous string) (Block, error) {
	if len(raw) > maxBlockWeight {
		return Block{}, ErrResponseLimit
	}
	if height < mainBIP34 || height > maxHeight {
		return Block{}, ErrInvalid
	}
	r := bytes.NewReader(raw)
	var msg wire.MsgBlock
	if err := msg.Deserialize(r); err != nil || r.Len() != 0 ||
		msg.SerializeSize() != len(raw) || msg.SerializeSizeStripped()*3+len(raw) > maxBlockWeight ||
		len(msg.Transactions) == 0 || len(msg.Transactions) > maxBlockEntries ||
		msg.Header.Version < 2 || msg.Header.Timestamp.Unix() <= 0 || msg.BlockHash().String() != hash {
		return Block{}, ErrInvalid
	}
	if msg.Header.PrevBlock.String() != previous {
		return Block{}, ErrChainChanged
	}
	ids := make([]chainhash.Hash, 0, len(msg.Transactions))
	seen := make(map[chainhash.Hash]struct{}, len(msg.Transactions))
	block := Block{Network: NetworkBitcoin, Height: height, Hash: hash, ParentHash: previous, Time: uint64(msg.Header.Timestamp.Unix())}
	var allInputs int
	for i, tx := range msg.Transactions {
		if ctx.Err() != nil {
			return Block{}, ctx.Err()
		}
		if len(tx.TxIn) == 0 || len(tx.TxIn) > maxBlockEntries-allInputs ||
			len(tx.TxOut) == 0 || len(tx.TxOut) > maxBlockEntries-len(block.Outputs) {
			return Block{}, ErrInvalid
		}
		allInputs += len(tx.TxIn)
		coinbase := i == 0
		if coinbase {
			script := tx.TxIn[0].SignatureScript
			if len(tx.TxIn) != 1 || !coinbaseOutpoint(tx.TxIn[0].PreviousOutPoint) ||
				len(script) > 100 || !hasCoinbaseHeight(script, height) {
				return Block{}, ErrInvalid
			}
		} else {
			for _, in := range tx.TxIn {
				if coinbaseOutpoint(in.PreviousOutPoint) {
					return Block{}, ErrInvalid
				}
			}
		}
		id := tx.TxHash()
		if _, repeated := seen[id]; repeated {
			return Block{}, ErrInvalid
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
		idText := id.String()
		var total uint64
		for j, out := range tx.TxOut {
			if out.Value < 0 || uint64(out.Value) > maxSats-total {
				return Block{}, ErrInvalid
			}
			value := uint64(out.Value)
			total += value
			block.Outputs = append(block.Outputs, Output{
				Outpoint:     Outpoint{Network: NetworkBitcoin, TxID: idText, Vout: uint32(j)},
				TxPosition:   uint32(i),
				ScriptPubKey: hex.EncodeToString(out.PkScript),
				Satoshis:     value,
				Coinbase:     coinbase,
			})
		}
	}
	if merkleRoot(ids) != msg.Header.MerkleRoot {
		return Block{}, ErrInvalid
	}
	if ctx.Err() != nil {
		return Block{}, ctx.Err()
	}
	return block, nil
}

func coinbaseOutpoint(out wire.OutPoint) bool {
	return out.Hash == (chainhash.Hash{}) && out.Index == math.MaxUint32
}

// BIP34 encodes height as the first coinbase script item, in minimally encoded
// signed magnitude. All supported heights require a direct push of 3 or 4 bytes.
func hasCoinbaseHeight(script []byte, height uint64) bool {
	var want [5]byte
	n := 1
	for h := height; h != 0; h >>= 8 {
		want[n] = byte(h)
		n++
	}
	if want[n-1]&0x80 != 0 {
		n++
	}
	want[0] = byte(n - 1)
	return bytes.HasPrefix(script, want[:n])
}

// The txids are in wire byte order. Bitcoin duplicates the final node at an
// odd level. The caller has already excluded repeated transaction IDs.
func merkleRoot(ids []chainhash.Hash) chainhash.Hash {
	var pair [2 * chainhash.HashSize]byte
	for len(ids) > 1 {
		for i := 0; i < len(ids); i += 2 {
			right := min(i+1, len(ids)-1)
			copy(pair[:chainhash.HashSize], ids[i][:])
			copy(pair[chainhash.HashSize:], ids[right][:])
			ids[i/2] = chainhash.DoubleHashH(pair[:])
		}
		ids = ids[:(len(ids)+1)/2]
	}
	return ids[0]
}
