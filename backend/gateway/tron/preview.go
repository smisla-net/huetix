package tron

import (
	"context"
	"strconv"
	"time"
)

type previewContextKey struct{}

// Preview is intentionally not a tronscan.Source method. Nothing from this
// full-node view enters the solidified cursor, inbox, Paid, or callback paths.
// Pacing, backoff and endpoint pinning are shared with authoritative requests.
func (c *Client) Preview(ctx context.Context, method, recipient string, lo, hi int64) ([]Event, error) {
	events, _, err := c.PreviewMeasured(ctx, method, recipient, lo, hi)
	return events, err
}

// PreviewMeasured also reports the number of actual optional HTTP starts
// (including errors) so the background loop can pace pages by their cost.
// Calls are synchronous and serial within each invocation; unrelated calls
// on the shared client have their own contexts and never affect this count.
func (c *Client) PreviewMeasured(ctx context.Context, method, recipient string, lo, hi int64) ([]Event, int, error) {
	var starts int
	ctx = context.WithValue(ctx, previewContextKey{}, &starts)
	events, err := c.preview(ctx, method, recipient, lo, hi)
	return events, starts, err
}

func (c *Client) preview(ctx context.Context, method, recipient string, lo, hi int64) ([]Event, error) {
	if hi-lo > 120000 || hi <= lo {
		return nil, invalid("preview time budget")
	}
	p, e := c.historyPage(ctx, method, recipient, lo, hi, "", true)
	if e != nil {
		return nil, e
	}
	if p.Next != "" || len(p.TxIDs) > 2 {
		return nil, invalid("preview candidate budget")
	}
	if len(p.TxIDs) == 0 {
		return nil, nil
	}
	a, e := ParseAddress(recipient)
	if e != nil {
		return nil, e
	}
	// Pin the full node's network independently of the solidified API. This
	// runs only on nonempty candidate pages. No speculative response is cached.
	gen, e := c.request(ctx, "/wallet/getblock", nil, map[string]any{"id_or_num": "0", "detail": false})
	if e != nil {
		return nil, e
	}
	if _, e = parseHeader(gen, "0"); e != nil {
		return nil, e
	}
	var events []Event
	for _, id := range p.TxIDs {
		info, e := c.request(ctx, "/wallet/gettransactioninfobyid", nil, map[string]any{"value": id, "visible": false})
		if e != nil {
			return nil, e
		}
		if len(info) == 0 {
			continue
		}
		if asString(info["id"]) != id {
			return nil, conflict("preview receipt id")
		}
		n, nok := integer(info["blockNumber"])
		ms, tok := integer(info["blockTimeStamp"])
		if !nok || !tok || n <= 0 || ms <= 0 {
			return nil, invalid("preview receipt identity")
		}
		if ms < lo || ms > hi || c.now().Sub(time.UnixMilli(ms)) > 2*time.Minute || time.UnixMilli(ms).After(c.now().Add(5*time.Second)) {
			continue
		}
		height := strconv.FormatInt(n, 10)
		block, e := c.request(ctx, "/wallet/getblock", nil, map[string]any{"id_or_num": height, "detail": true})
		if e != nil {
			return nil, e
		}
		h, e := parseHeader(block, height)
		if e != nil {
			return nil, e
		}
		if h.TimeMS != ms {
			return nil, conflict("preview inclusion timestamp")
		}
		txs, ok := block["transactions"].([]any)
		if !ok {
			return nil, invalid("preview block membership")
		}
		var tx map[string]any
		for _, v := range txs {
			x, ok := asObj(v)
			if !ok || !validID(asString(x["txID"])) {
				return nil, invalid("preview block body")
			}
			if x["txID"] == id {
				if tx != nil {
					return nil, conflict("nonunique preview block membership")
				}
				tx = x
			}
		}
		if tx == nil || validBody(tx, id) != nil {
			return nil, conflict("preview transaction body")
		}
		res, e := verifyExecution(method, id, a, tx, info, h)
		if e != nil {
			return nil, e
		}
		events = append(events, res.Events...)
	}
	if len(events) == 0 {
		return nil, nil
	}
	// Read the financial boundary last: it may have advanced while the numbered
	// full block was being verified. A solidified transfer is not waiting for the network.
	if _, e := c.header(ctx, "0"); e != nil {
		return nil, e
	}
	solid, e := c.freshSolidHead(ctx)
	if e != nil {
		return nil, e
	}
	live := events[:0]
	for _, v := range events {
		if v.BlockNumber <= solid.Number {
			continue
		}
		if v.TimeMS <= solid.TimeMS {
			return nil, conflict("preview receipt not after solidified head")
		}
		live = append(live, v)
	}
	return live, nil
}
