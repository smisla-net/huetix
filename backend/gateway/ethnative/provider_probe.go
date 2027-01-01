package ethnative

import (
	"context"
	"encoding/json"

	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

// CheckRead probes the same full-block and receipt RPCs used by the native
// scanner at a previously verified height. It never advances a cursor, emits
// an event or interprets the sampled transaction as a payment.
func (c *Client) CheckRead(ctx context.Context, h ethsource.Header) error {
	return c.checkRead(ctx, h, 2)
}

func (c *Client) checkRead(ctx context.Context, h ethsource.Header, remaining int) error {
	raws, err := c.request(ctx, []call{rpc(1, "eth_getBlockByNumber", numeric(h.Height), true)}, maxBlockBody)
	if err != nil {
		return err
	}
	var b block
	if json.Unmarshal(raws[0], &b) != nil || b.Transactions == nil || len(b.Transactions) >= maxBlockTx {
		return evidence("missing full block")
	}
	id, ok := hash(b.Hash)
	n, nok := quantity(b.Number)
	gas, gok := quantity(b.GasUsed)
	if !ok || !nok || id != h.Hash || n != h.Height || !gok || (gas == 0) != (len(b.Transactions) == 0) {
		return evidence("unexpected probe block")
	}
	for i, t := range b.Transactions {
		tx, err := t.identity(h, int64(i))
		if err != nil {
			return err
		}
		if string(t.To) == "null" {
			continue
		} // contract creation
		var dst string
		if json.Unmarshal(t.To, &dst) != nil {
			return evidence("missing destination")
		}
		to, tok := hexFixed(dst, 20)
		from, fok := hexFixed(t.From, 20)
		limit, lok := quantity(t.Gas)
		if !tok || !fok || !lok {
			return evidence("incomplete transaction")
		}
		return c.verifyReceipt(ctx, &Event{Height: h.Height, BlockHash: h.Hash, TxHash: tx, TxIndex: int64(i), From: from, To: to, GasLimit: limit})
	}
	// An empty block (or one containing only contract creation) does not
	// exercise receipts. Walk at most two canonical parents, within the same
	// deadline. With no usable sample the previous provider stays in service.
	if parent, ok := hash(b.ParentHash); ok && remaining > 0 && h.Height > 0 {
		return c.checkRead(ctx, ethsource.Header{Height: h.Height - 1, Hash: parent}, remaining-1)
	}
	return evidence("receipt sample unavailable")
}
