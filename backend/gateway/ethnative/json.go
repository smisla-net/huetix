package ethnative

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"unicode/utf8"
)

// Verify source bytes before encoding/json can collapse duplicate fields.
// Mainnet RPC field names are ASCII, including in headers, logs and receipts.
// Reject non-ASCII keys because Unicode simple folding can alias e.g. status.
// The wire length has already been capped in call; depth and object member
// limits prevent deeply nested or artificially wide extension fields.
func uniqueRPC(body []byte) bool {
	if !utf8.Valid(body) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	var walk func(int) bool
	walk = func(depth int) bool {
		if depth > 32 {
			return false
		}
		v, err := d.Token()
		if err != nil {
			return false
		}
		delim, container := v.(json.Delim)
		if !container {
			return true
		}
		switch delim {
		case '{':
			seen := map[string]struct{}{}
			for d.More() {
				k, e := d.Token()
				key, ok := k.(string)
				if e != nil || !ok || len(key) > 128 || len(seen) >= 1024 {
					return false
				}
				for i := range len(key) {
					if key[i] < 0x20 || key[i] >= 0x7f {
						return false
					}
				}
				key = strings.ToLower(key)
				if _, dup := seen[key]; dup {
					return false
				}
				seen[key] = struct{}{}
				if !walk(depth + 1) {
					return false
				}
			}
			end, e := d.Token()
			return e == nil && end == json.Delim('}')
		case '[':
			for d.More() {
				if !walk(depth + 1) {
					return false
				}
			}
			end, e := d.Token()
			return e == nil && end == json.Delim(']')
		default:
			return false
		}
	}
	if !walk(0) {
		return false
	}
	_, e := d.Token()
	return e == io.EOF
}
