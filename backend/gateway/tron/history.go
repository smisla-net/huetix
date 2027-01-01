package tron

import (
	"context"
	"net/url"
	"strconv"
	"strings"
)

const pageLimit = 200

// ErrFingerprintCycle identifies a fully validated page whose continuation
// repeats the one requested. It is never a successful page or coverage.
var ErrFingerprintCycle = invalid("repeated history fingerprint")

func fingerprintOK(s string) bool {
	if len(s) > 2048 {
		return false
	}
	return strings.IndexFunc(s, func(r rune) bool { return r < 33 || r > 126 }) < 0
}

// One complete page of hints, NOT a coverage proof. A history worker saves the
// candidate jobs, fixed query and continuation together, detects long cycles,
// and retries delayed-index windows independently of this call.
func (c *Client) HistoryPage(ctx context.Context, method, recipient string, lowerMS, upperMS int64, fingerprint string) (Page, error) {
	return c.historyPage(ctx, method, recipient, lowerMS, upperMS, fingerprint, false)
}
func (c *Client) historyPage(ctx context.Context, method, recipient string, lowerMS, upperMS int64, fingerprint string, provisional bool) (Page, error) {
	a, e := ParseAddress(recipient)
	if e != nil {
		return Page{}, e
	}
	if lowerMS < 0 || upperMS <= lowerMS || upperMS-lowerMS > 3600000 || !fingerprintOK(fingerprint) {
		return Page{}, invalid("invalid history window or cursor")
	}
	low := lowerMS
	if low > 0 {
		low--
	}
	q := url.Values{"only_confirmed": {"true"}, "only_to": {"true"}, "limit": {"200"}, "order_by": {"block_timestamp,asc"}, "min_timestamp": {strconv.FormatInt(low, 10)}, "max_timestamp": {strconv.FormatInt(upperMS, 10)}}
	if provisional {
		q.Del("only_confirmed")
		q.Set("only_unconfirmed", "true")
	}
	path := "/v1/accounts/" + a.Base58 + "/transactions"
	switch method {
	case USDT:
		path += "/trc20"
		q.Set("contract_address", USDTContract)
	case TRX:
	default:
		return Page{}, invalid("unsupported method")
	}
	if fingerprint != "" {
		q.Set("fingerprint", fingerprint)
	}
	if !provisional {
		if e := c.mainnet(ctx, c.scanGenesisMaxAge); e != nil {
			return Page{}, e
		}
	}
	// The private provisional caller qualifies both genesis APIs before it
	// can emit anything; do not take the financial client's genesis lock.
	b, e := c.request(ctx, path, q, nil)
	if e != nil {
		return Page{}, e
	}
	rows, ok := b["data"].([]any)
	meta, metaOK := asObj(b["meta"])
	size, szOK := integer(meta["page_size"])
	at, atOK := integer(meta["at"])
	if b["success"] != true || !ok || !metaOK || !atOK || at <= 0 || !szOK || size != int64(len(rows)) || len(rows) > pageLimit {
		return Page{}, invalid("invalid history envelope or page size")
	}
	var next string
	if v, exists := meta["fingerprint"]; exists {
		var ok bool
		next, ok = v.(string)
		if !ok || next == "" || !fingerprintOK(next) {
			return Page{}, invalid("invalid history fingerprint")
		}
	}
	if len(rows) == 0 && next != "" || len(rows) == pageLimit && next == "" {
		return Page{}, invalid("ambiguous history continuation")
	}
	if raw, exists := meta["links"]; exists {
		links, ok := asObj(raw)
		if !ok {
			return Page{}, invalid("invalid history links")
		}
		if raw, exists := links["next"]; exists {
			s, ok := raw.(string)
			u, e := url.Parse(s)
			if !ok || e != nil || next == "" || u.User != nil || u.Fragment != "" || u.Scheme+"://"+u.Host != c.origin || u.Path != path || u.Query().Get("fingerprint") != next {
				return Page{}, invalid("contradictory next link")
			}
			// A link may omit re-stating filters, but must not give them
			// conflicting values. Never fetch the supplied URL itself.
			params, parseErr := url.ParseQuery(u.RawQuery)
			if parseErr != nil {
				return Page{}, invalid("malformed pagination parameters")
			}
			for k, vs := range params {
				want := q.Get(k)
				if k == "fingerprint" {
					want = next
				}
				if len(vs) != 1 || want == "" || vs[0] != want {
					return Page{}, invalid("changed pagination query")
				}
			}

		}
	}
	p := Page{Next: next}
	seen := map[string]bool{}
	var prev int64
	for _, raw := range rows {
		row, ok := asObj(raw)
		if !ok {
			return Page{}, invalid("invalid history row")
		}
		t, ok := integer(row["block_timestamp"])
		if !ok || t <= 0 || t < low || t > upperMS || t < prev {
			return Page{}, invalid("unordered or out-of-window history")
		}
		prev = t
		txID := asString(row["txID"])
		if method == USDT {
			txID = asString(row["transaction_id"])
		}
		if !validID(txID) {
			return Page{}, invalid("invalid history transaction ID")
		}
		if method == USDT {
			typ := asString(row["type"])
			if typ == "" {
				return Page{}, invalid("missing token row type")
			}
			if typ != "Transfer" {
				continue
			}
			info, ok := asObj(row["token_info"])
			if !ok {
				return Page{}, invalid("missing token metadata")
			}
			token, e := ParseAddress(asString(info["address"]))
			if e != nil {
				return Page{}, invalid("invalid token metadata address")
			}
			to, e := ParseAddress(asString(row["to"]))
			if e != nil {
				return Page{}, invalid("invalid token recipient")
			}
			if token.Base58 != USDTContract || to != a {
				continue
			}
		} else if _, ok := asObj(row["raw_data"]); !ok {
			return Page{}, invalid("missing native history body")
		}
		if !seen[txID] {
			p.TxIDs = append(p.TxIDs, txID)
			seen[txID] = true
		}
	}
	if next != "" && next == fingerprint {
		return Page{}, ErrFingerprintCycle
	}
	return p, nil
}
