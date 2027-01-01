package scanner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Only the Workspace transport can distinguish a valid null receipt from
// a failed request, an ambiguous envelope or a missing result.
var errReceiptNotIndexed = fmt.Errorf("%w: eth_getTransactionReceipt returned no result", ErrUnavailable)

type receiptReader interface {
	Receipt(context.Context, string) (Receipt, error)
}

type receiptBlock struct {
	hash string
	rows []json.RawMessage
}

// Bound the number of rows before materializing any logs. Unrelated
// transactions are only used to check the ordered identity of the list.
func (h *HTTP) blockReceipts(ctx context.Context, height uint64, hash string) ([]json.RawMessage, error) {
	if !h.workspace {
		return nil, ErrUnavailable
	}
	var raw json.RawMessage
	if err := h.call(ctx, "eth_getBlockReceipts", []any{hexQ(height)}, &raw); err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if token, err := d.Token(); err != nil || token != json.Delim('[') {
		return nil, ErrInvalid
	}
	seen := make(map[string]bool)
	var rows []json.RawMessage
	for d.More() {
		var row json.RawMessage
		var id struct{ TransactionHash, BlockHash, BlockNumber, TransactionIndex string }
		if len(rows) >= 8192 || d.Decode(&row) != nil || json.Unmarshal(row, &id) != nil {
			return nil, ErrInvalid
		}
		tx := strings.ToLower(id.TransactionHash)
		if !hexN(tx, 32) || seen[tx] || !strings.EqualFold(id.BlockHash, hash) ||
			id.BlockNumber != hexQ(height) || id.TransactionIndex != hexQ(uint64(len(rows))) {
			return nil, ErrInvalid
		}
		seen[tx] = true
		rows = append(rows, row)
	}
	return rows, ctx.Err()
}

// ReadEventReceipt fetches the candidate for a previously observed finalized
// event. The caller still verifies its status, canonical header and log data.
func ReadEventReceipt(ctx context.Context, source receiptReader, event Event) (Receipt, error) {
	var block receiptBlock
	return block.read(ctx, source, event)
}

func (block *receiptBlock) read(ctx context.Context, source receiptReader, event Event) (Receipt, error) {
	r, err := source.Receipt(ctx, event.TxHash)
	if err != errReceiptNotIndexed {
		return r, err
	}
	if err := ctx.Err(); err != nil {
		return Receipt{}, err
	}
	if event.BlockHeight == 0 || !hexN(event.BlockHash, 32) || !hexN(event.TxHash, 32) {
		return Receipt{}, ErrInvalid
	}
	if pinned, ok := source.(confirmedSource); ok {
		source = pinned.Source
	}
	client, ok := source.(interface {
		blockReceipts(context.Context, uint64, string) ([]json.RawMessage, error)
	})
	if !ok {
		return Receipt{}, err
	}
	if block.hash != event.BlockHash {
		rows, err := client.blockReceipts(ctx, event.BlockHeight, event.BlockHash)
		if err != nil {
			return Receipt{}, err
		}
		block.hash, block.rows = event.BlockHash, rows
	}
	var selected Receipt
	if event.TxIndex >= uint64(len(block.rows)) || json.Unmarshal(block.rows[event.TxIndex], &selected) != nil ||
		!strings.EqualFold(selected.Tx, event.TxHash) || selected.Number != hexQ(event.BlockHeight) {
		return Receipt{}, ErrInvalid
	}
	return selected, ctx.Err()
}
