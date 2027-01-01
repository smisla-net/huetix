//go:build linux

package epusdtreceiver

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const receiverFrontLimit = 4096

var receiverBNBAddress = regexp.MustCompile(`^0x[0-9a-f]{40}$`)
var receiverBNBSignature = regexp.MustCompile(`^[0-9a-f]{32}$`)
var receiverTRONIndex = regexp.MustCompile("^(0|[1-9][0-9]{0,9})$")
var receiverTRONRaw = regexp.MustCompile("^[1-9][0-9]{0,77}$")
var tonDecimalRE = regexp.MustCompile("^(0|[1-9][0-9]*)([.][0-9]+)?$")
var stagingReceiverTrade = regexp.MustCompile(`^[A-Za-z0-9]{18}$`)

func parseReceiverFrontFields(raw []byte, maxFields int) (map[string]json.RawMessage, bool) {
	if len(raw) == 0 || len(raw) > receiverFrontLimit || !utf8.Valid(raw) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	k, e := d.Token()
	if e != nil || k != json.Delim('{') {
		return nil, false
	}
	f := make(map[string]json.RawMessage, maxFields)
	for d.More() {
		k, e = d.Token()
		n, ok := k.(string)
		if e != nil || !ok || f[n] != nil || len(f) == maxFields {
			return nil, false
		}
		var v json.RawMessage
		if d.Decode(&v) != nil {
			return nil, false
		}
		f[n] = v
	}
	if k, e = d.Token(); e != nil || k != json.Delim('}') {
		return nil, false
	}
	if _, e = d.Token(); e != io.EOF {
		return nil, false
	}
	return f, true
}

// The gateway accepts all valid Unicode scalar values as an external order
// ID, including U+FFFD. Reject only malformed UTF-8 or unpaired surrogate
// escapes (encoding/json would otherwise replace them with that valid rune).
func tronScalarEncodings(b []byte) bool {
	if len(b) < 2 || b[0] != '"' || b[len(b)-1] != '"' || !utf8.Valid(b) {
		return false
	}
	end := len(b) - 1
	for i := 1; i < end; i++ {
		if b[i] != '\\' {
			continue
		}
		i++
		if i >= end {
			return false
		}
		if b[i] != 'u' {
			continue
		}
		if i+4 >= end {
			return false
		}
		x, err := strconv.ParseUint(string(b[i+1:i+5]), 16, 16)
		if err != nil {
			return false
		}
		i += 4
		if x >= 0xdc00 && x <= 0xdfff {
			return false
		}
		if x >= 0xd800 && x <= 0xdbff {
			if i+6 >= end || b[i+1] != '\\' || b[i+2] != 'u' {
				return false
			}
			lo, err := strconv.ParseUint(string(b[i+3:i+7]), 16, 16)
			if err != nil || lo < 0xdc00 || lo > 0xdfff {
				return false
			}
			i += 6
		}
	}
	return true
}

func tonExactDecimal(s string, scale int) (string, bool) {
	if len(s) > 80 || !tonDecimalRE.MatchString(s) {
		return "", false
	}
	if i := strings.IndexByte(s, '.'); i >= 0 {
		if len(s)-i-1 > scale {
			return "", false
		}
		s = strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
	}
	return s, s != "0"
}
