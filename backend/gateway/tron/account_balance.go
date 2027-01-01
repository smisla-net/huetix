package tron

import (
	"context"
	"encoding/json"
	"net/url"
	"time"
)

// AccountBalance is an optional confirmed snapshot for an explicit owner
// refresh. Its two results are base-unit digits or empty if absent.
func (c *Client) AccountBalance(ctx context.Context, recipient string) (trx, usdt string, err error) {
	a, err := ParseAddress(recipient)
	if err != nil {
		return "", "", err
	}
	if c.origin != tronGridOrigin || c.balanceHTTP == nil {
		return "", "", ErrSource
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	doc, err := c.requestWithPolicy(ctx, "/v1/accounts/"+a.Base58, url.Values{"only_confirmed": {"true"}}, nil, true)
	if err != nil {
		return "", "", err
	}
	rows, ok := doc["data"].([]any)
	if doc["success"] != true || !ok || len(rows) != 1 {
		return "", "", invalid("account balance envelope")
	}
	account, ok := asObj(rows[0])
	if !ok {
		return "", "", invalid("account balance record")
	}
	switch raw := account["balance"].(type) {
	case json.Number:
		trx = raw.String()
	case string:
		trx = raw
	}
	if tokens, ok := account["trc20"].([]any); ok {
		for _, token := range tokens {
			record, ok := asObj(token)
			if value, present := record[USDTContract]; ok && present {
				usdt = asString(value)
			}
		}
	}
	return trx, usdt, nil
}
