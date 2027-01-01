package bscassetquote

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func parseUSDC(body []byte) (string, time.Time, bool) {
	m, ok := object(body)
	if !ok || !strings.EqualFold(text(m["id"]), USDCContract) ||
		text(m["chain"]) != "bsc" || string(m["decimals"]) != "18" {
		return "", time.Time{}, false
	}
	s, ok := object(m["summary"])
	if !ok {
		return "", time.Time{}, false
	}
	// Some DexPaprika payloads repeat asset coordinates in the summary.
	// If repeated, each must agree with the required top-level identity.
	if id, present := s["id"]; present && !strings.EqualFold(text(id), USDCContract) {
		return "", time.Time{}, false
	}
	if chain, present := s["chain"]; present && text(chain) != "bsc" {
		return "", time.Time{}, false
	}
	if decimals, present := s["decimals"]; present && string(decimals) != "18" {
		return "", time.Time{}, false
	}
	rate := string(s["price_usd"]) // numeric JSON lexeme, not a JSON string
	at, ok := rfc3339UTC(text(m["last_updated"]))
	return rate, at, ok && positiveDecimal(rate)
}

func parseBNB(body []byte) (string, time.Time, bool) {
	m, ok := object(body)
	var failures []json.RawMessage
	if !ok || len(m) != 2 || json.Unmarshal(m["error"], &failures) != nil || failures == nil || len(failures) != 0 {
		return "", time.Time{}, false
	}
	result, ok := object(m["result"])
	var rows, trade []json.RawMessage
	if !ok || len(result) != 2 || !positiveID(text(result["last"])) ||
		json.Unmarshal(result["BNBUSD"], &rows) != nil || len(rows) != 1 ||
		json.Unmarshal(rows[0], &trade) != nil || len(trade) != 7 || !positiveID(string(trade[6])) {
		return "", time.Time{}, false
	}
	rate := text(trade[0])              // Kraken spot price is decimal text
	at, ok := unixUTC(string(trade[2])) // The cursor "last" is not trade time.
	return rate, at, ok && positiveDecimal(rate)
}

func rfc3339UTC(stamp string) (time.Time, bool) {
	if len(stamp) < 20 || len(stamp) > 30 || !strings.HasSuffix(stamp, "Z") {
		return time.Time{}, false
	}
	// Go time.Parse accepts extra fractional digits and truncates them.
	// Never silently round provider timestamps.
	if len(stamp) > 20 && (stamp[19] != '.' || !onlyDigits(stamp[20:len(stamp)-1])) {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	return at.UTC(), err == nil && !at.IsZero()
}

func unixUTC(raw string) (time.Time, bool) {
	seconds, fractional, _ := strings.Cut(raw, ".")
	if len(seconds) > 10 || len(fractional) > 9 || !positiveDecimal(raw) {
		return time.Time{}, false
	}
	sec, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil || sec <= 0 {
		return time.Time{}, false
	}
	nsec, err := strconv.ParseInt(fractional+strings.Repeat("0", 9-len(fractional)), 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(sec, nsec).UTC(), true
}

func positiveDecimal(raw string) bool {
	if len(raw) == 0 || len(raw) > 64 {
		return false
	}
	integer, fractional, dot := strings.Cut(raw, ".")
	if !onlyDigits(integer) || (len(integer) > 1 && integer[0] == '0') || (dot && !onlyDigits(fractional)) {
		return false
	}
	return strings.ContainsAny(raw, "123456789")
}

func onlyDigits(raw string) bool {
	if raw == "" {
		return false
	}
	for i := range raw {
		if raw[i] < '0' || raw[i] > '9' {
			return false
		}
	}
	return true
}

func positiveID(raw string) bool {
	if !onlyDigits(raw) || len(raw) > 20 || raw[0] == '0' {
		return false
	}
	_, err := strconv.ParseUint(raw, 10, 64)
	return err == nil
}

func text(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// object retains original values and rejects duplicate names rather than
// accepting the last instance (including duplicate escaped keys).
func object(raw []byte) (map[string]json.RawMessage, bool) {
	if !utf8.Valid(raw) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	out := make(map[string]json.RawMessage)
	for d.More() {
		tok, err := d.Token()
		name, ok := tok.(string)
		if err != nil || !ok {
			return nil, false
		}
		if _, exists := out[name]; exists {
			return nil, false
		}
		var item json.RawMessage
		if err := d.Decode(&item); err != nil {
			return nil, false
		}
		out[name] = item
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return nil, false
	}
	_, err := d.Token()
	return out, err == io.EOF
}
