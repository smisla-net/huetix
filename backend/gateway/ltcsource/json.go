package ltcsource

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
)

func hexText(s string, cap int, empty bool) bool {
	if (!empty && len(s) == 0) || len(s)%2 != 0 || len(s) > cap {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func validHash(s string) bool {
	return len(s) == 64 && hexText(s, 64, false) && s != strings.Repeat("0", 64)
}

func readString(raw json.RawMessage) string {
	s, _ := readStrictString(raw)
	return s
}

func readStrictString(raw json.RawMessage) (string, bool) {
	var s string
	if len(raw) < 2 || raw[0] != '"' || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func readUint32(raw json.RawMessage) (uint32, bool) {
	s := string(raw)
	if !digits(s, 10) || (len(s) > 1 && s[0] == '0') {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, 32)
	return uint32(v), err == nil
}

func readLitoshis(raw json.RawMessage) (uint64, bool) {
	left, right, fraction := strings.Cut(string(raw), ".")
	if !digits(left, 8) || (len(left) > 1 && left[0] == '0') || (fraction && !digits(right, 8)) {
		return 0, false
	}
	d, err := strconv.ParseUint(left+right+strings.Repeat("0", 8-len(right)), 10, 64)
	return d, err == nil && d <= maxLitoshis
}

func digits(s string, cap int) bool {
	if len(s) == 0 || len(s) > cap {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// Decode only bounded container shapes. Never let duplicate choice-relevant
// object keys be silently collapsed into the final value.
func readObject(raw []byte, cap int) (map[string]json.RawMessage, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	m := make(map[string]json.RawMessage)
	for d.More() {
		t, err := d.Token()
		k, ok := t.(string)
		if err != nil || !ok || len(k) == 0 || len(k) > 80 || len(m) >= cap {
			return nil, false
		}
		if _, duplicate := m[k]; duplicate {
			return nil, false
		}
		var v json.RawMessage
		if d.Decode(&v) != nil {
			return nil, false
		}
		m[k] = v
	}
	t, err := d.Token()
	_, end := d.Token()
	if err != nil || t != json.Delim('}') || end != io.EOF {
		return nil, false
	}
	return m, true
}

func readArray(raw []byte, cap int) ([]json.RawMessage, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('[') {
		return nil, false
	}
	var a []json.RawMessage
	for d.More() {
		var v json.RawMessage
		if len(a) >= cap || d.Decode(&v) != nil {
			return nil, false
		}
		a = append(a, v)
	}
	t, err := d.Token()
	_, end := d.Token()
	if err != nil || t != json.Delim(']') || end != io.EOF {
		return nil, false
	}
	return a, true
}
