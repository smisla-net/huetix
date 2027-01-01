package bnbsource

import (
	"context"
	"encoding/json"
)

// workspaceBlockReceipts lives for one already validated finalized block.
// It fetches the block receipt list only for an explicitly missing receipt.
type workspaceBlockReceipts struct {
	rpc       *httpRPC
	header    Header
	positions map[string]uint64
	rows      []json.RawMessage
}

func (b *workspaceBlockReceipts) read(ctx context.Context, e Event) (json.RawMessage, error) {
	raw, initial, err := b.rpc.callWithRetry(ctx, "eth_getTransactionReceipt", []any{e.TxHash})
	if err != nil || !initial || !nullResult(raw) || ctx.Err() != nil {
		return checkedRPCResult(ctx, raw, err, transactionReceiptLimit)
	}
	if b.rows == nil {
		rows, err := b.readBlockReceipts(ctx)
		if err != nil {
			return nil, err
		}
		b.rows = rows
	}
	return b.rows[e.TxIndex], nil
}

func (b *workspaceBlockReceipts) readBlockReceipts(ctx context.Context) ([]json.RawMessage, error) {
	raw, err := b.rpc.Call(ctx, "eth_getBlockReceipts", []any{numberedTag(b.header.Height)})
	raw, err = checkedRPCResult(ctx, raw, err, blockReceiptsLimit)
	if err != nil {
		return nil, err
	}
	rows := make([]json.RawMessage, 0, len(b.positions))
	count, err := visitArray(raw, MaxTransactions, func(i uint64, row json.RawMessage) error {
		if len(row) > transactionReceiptLimit {
			return ErrLimit
		}
		m, ok := object(row)
		if !ok {
			return refused("block receipt object")
		}
		height, hOK := quantity64(text(m["blockNumber"]))
		index, iOK := quantity64(text(m["transactionIndex"]))
		position, exists := b.positions[fixedHex(text(m["transactionHash"]), 32)]
		if !hOK || height != b.header.Height || !iOK || index != i || !exists || position != i ||
			fixedHex(text(m["blockHash"]), 32) != b.header.Hash {
			return refused("ordered block receipt identity")
		}
		rows = append(rows, row)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if count != uint64(len(b.positions)) {
		return nil, refused("complete block receipt count")
	}
	return rows, nil
}
