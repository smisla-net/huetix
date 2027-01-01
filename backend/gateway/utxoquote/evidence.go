package utxoquote

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

func parseCoinbase(body []byte, product string) (string, time.Time, bool) {
	fields, ok := object(body)
	if !ok || !positiveUint(string(fields["trade_id"])) || !positiveDecimal(text(fields["size"])) {
		return "", time.Time{}, false
	}
	// Coinbase identifies the market by the request path. If the response
	// supplies the product as well, it must identify the same market.
	if id, present := fields["product_id"]; present && text(id) != product {
		return "", time.Time{}, false
	}
	stamp := text(fields["time"])
	if len(stamp) < 20 || len(stamp) > 30 || !strings.HasSuffix(stamp, "Z") ||
		(len(stamp) > 20 && (stamp[19] != '.' || !digits(stamp[20:len(stamp)-1]))) {
		return "", time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	rate, ok := canonicalRate(text(fields["price"]))
	return rate, at.UTC(), err == nil && !at.IsZero() && ok
}

func parseKraken(body []byte, pair string) (string, time.Time, bool) {
	fields, ok := object(body)
	var failures []json.RawMessage
	if !ok || len(fields) != 2 || json.Unmarshal(fields["error"], &failures) != nil ||
		failures == nil || len(failures) != 0 {
		return "", time.Time{}, false
	}
	result, ok := object(fields["result"])
	var rows, trade []json.RawMessage
	if !ok || len(result) != 2 || !positiveUint(text(result["last"])) ||
		json.Unmarshal(result[pair], &rows) != nil || len(rows) != 1 ||
		json.Unmarshal(rows[0], &trade) != nil || len(trade) != 7 || !positiveUint(string(trade[6])) {
		return "", time.Time{}, false
	}
	if !positiveDecimal(text(trade[1])) || text(trade[3]) == "" || text(trade[4]) == "" ||
		len(trade[5]) == 0 || trade[5][0] != '"' {
		return "", time.Time{}, false
	}
	// The row timestamp is the execution time. The cursor can refer to
	// something else, and float64 would lose precision at the cutoff.
	at, validTime := unixUTC(string(trade[2]))
	rate, validRate := canonicalRate(text(trade[0]))
	return rate, at, validTime && validRate
}

func canonicalRate(raw string) (string, bool) {
	if !positiveDecimal(raw) {
		return "", false
	}
	whole, fractional, _ := strings.Cut(raw, ".")
	fractional = strings.TrimRight(fractional, "0")
	n, err := strconv.ParseUint(whole, 10, 32)
	if err != nil || len(fractional) > 8 || n > 1_000_000_000 || n == 1_000_000_000 && fractional != "" {
		return "", false
	}
	if fractional == "" {
		return whole, true
	}
	return whole + "." + fractional, true
}

func unixUTC(raw string) (time.Time, bool) {
	seconds, fraction, _ := strings.Cut(raw, ".")
	if len(seconds) > 10 || len(fraction) > 9 || !positiveDecimal(raw) {
		return time.Time{}, false
	}
	sec, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil || sec <= 0 {
		return time.Time{}, false
	}
	nsec, err := strconv.ParseInt(fraction+strings.Repeat("0", 9-len(fraction)), 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(sec, nsec).UTC(), true
}

func positiveDecimal(raw string) bool {
	whole, fraction, dot := strings.Cut(raw, ".")
	return digits(whole) && (len(whole) == 1 || whole[0] != '0') &&
		(!dot || digits(fraction)) && strings.ContainsAny(raw, "123456789")
}

func digits(raw string) bool {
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

func positiveUint(raw string) bool {
	if !digits(raw) || raw[0] == '0' {
		return false
	}
	_, err := strconv.ParseUint(raw, 10, 64)
	return err == nil
}

func text(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

func object(raw []byte) (map[string]json.RawMessage, bool) {
	if !utf8.Valid(raw) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage)
	for d.More() {
		tok, err := d.Token()
		name, ok := tok.(string)
		if err != nil || !ok {
			return nil, false
		}
		if _, duplicate := fields[name]; duplicate {
			return nil, false
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return nil, false
		}
		fields[name] = value
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return nil, false
	}
	_, err := d.Token()
	return fields, err == io.EOF
}
