package bepusdtimport

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"time"
	"unicode/utf8"
)

const (
	ArchiveFormat    = "huetix-bepusdt-history-json-v1"
	ArchiveTimeBasis = "UTC"
	MaxArchiveBytes  = 4 << 20
)

// ErrInvalidArchive never includes the filename, a decoder excerpt, an
// input field name, a raw value, or an error from the caller's reader.
var ErrInvalidArchive = errors.New("bepusdt import preview: invalid offline archive")

// ArchivePreview describes only a locally parsed, normalized archive. The
// digest identifies input bytes; it is not a source or owner attestation.
type ArchivePreview struct {
	ArchiveSHA256 string
	Report        Report
}

// PreviewArchive reads at most MaxArchiveBytes+1 bytes from the caller's
// trusted, finite offline reader. No path, compressor, DB/HTTP adapter or
// serializer is supplied here. The archive cannot select the target, grant
// authority, provide target receipts or apply any settings. All output is a
// dry run; receipt validation and separate authorization belong to a future
// archive-only writer.
func PreviewArchive(r io.Reader, mappings []Mapping, target Target) (ArchivePreview, error) {
	s, digest, err := DecodeArchive(r)
	if err != nil {
		return ArchivePreview{}, err
	}
	report, err := Preview(s, mappings, target)
	if err != nil {
		return ArchivePreview{}, err
	}
	return ArchivePreview{ArchiveSHA256: digest, Report: report}, nil
}

// DecodeArchive provides typed, allowlisted source data for trusted offline
// operator code only. The original identifiers remain private in memory and
// must not be sent to app responses or logs. Neither selected fields nor the
// byte digest grant source, target, project or writer authority.
func DecodeArchive(r io.Reader) (Snapshot, string, error) {
	if r == nil {
		return Snapshot{}, "", ErrInvalidArchive
	}
	b, err := io.ReadAll(io.LimitReader(r, MaxArchiveBytes+1))
	if err != nil || len(b) == 0 || len(b) > MaxArchiveBytes || !utf8.Valid(b) || bytes.IndexByte(b, '\\') >= 0 {
		return Snapshot{}, "", ErrInvalidArchive
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var format, clock string
	var s Snapshot
	if !archiveObject(d, map[string]archiveField{
		"format":         archiveText(&format, 64, nil),
		"source_profile": archiveText(&s.Profile, 80, nil),
		"origin":         archiveText(&s.Origin, 32, func(x string) bool { return lowerHex(x, 32) && x != "00000000000000000000000000000000" }),
		"time_basis":     archiveText(&clock, 8, nil),
		"orders":         func(d *json.Decoder) bool { return archiveReadArray(d, maxRows, &s.Orders, archiveOrder) },
		"wallets":        func(d *json.Decoder) bool { return archiveReadArray(d, maxRows, &s.Wallets, archiveWallet) },
		"settings":       func(d *json.Decoder) bool { return archiveSettings(d, &s) },
	}) || format != ArchiveFormat || s.Profile != SourceProfile || clock != ArchiveTimeBasis {
		return Snapshot{}, "", ErrInvalidArchive
	}
	if _, err = d.Token(); err != io.EOF {
		return Snapshot{}, "", ErrInvalidArchive
	}
	sum := sha256.Sum256(b)
	return s, hex.EncodeToString(sum[:]), nil
}

type archiveField func(*json.Decoder) bool

// Token-level keys are case-sensitive, required and unique at every object.
// DisallowUnknownFields alone would not reject duplicate or case aliases.
func archiveObject(d *json.Decoder, fields map[string]archiveField) bool {
	if !archiveDelimiter(d, '{') {
		return false
	}
	seen := make(map[string]bool, len(fields))
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		read, known := fields[key]
		if err != nil || !ok || !known || seen[key] || !read(d) {
			return false
		}
		seen[key] = true
	}
	return len(seen) == len(fields) && archiveDelimiter(d, '}')
}
func archiveDelimiter(d *json.Decoder, want json.Delim) bool {
	t, err := d.Token()
	return err == nil && t == want
}
func archiveReadArray[T any](d *json.Decoder, limit int, dest *[]T, read func(*json.Decoder) (T, bool)) bool {
	if !archiveDelimiter(d, '[') {
		return false
	}
	for d.More() {
		if len(*dest) >= limit {
			return false
		}
		v, ok := read(d)
		if !ok {
			return false
		}
		*dest = append(*dest, v)
	}
	return archiveDelimiter(d, ']')
}
func archiveText(dest *string, max int, valid func(string) bool) archiveField {
	return func(d *json.Decoder) bool {
		t, err := d.Token()
		s, ok := t.(string)
		if err != nil || !ok || len(s) > max || (valid != nil && !valid(s)) {
			return false
		}
		*dest = s
		return true
	}
}
func archiveID(dest *string, limit int, empty bool) archiveField {
	return archiveText(dest, limit, func(s string) bool { return (empty && s == "") || asciiID(s, limit) })
}
func archiveMarketMethod(dest *string, empty bool) archiveField {
	return archiveText(dest, 32, func(s string) bool {
		if s == "" {
			return empty
		}
		for i := range len(s) {
			c := s[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.') {
				return false
			}
		}
		return true
	})
}
func archiveFiat(dest *string) archiveField {
	return archiveText(dest, 3, func(s string) bool {
		if len(s) != 3 {
			return false
		}
		return s[0] >= 'A' && s[0] <= 'Z' && s[1] >= 'A' && s[1] <= 'Z' && s[2] >= 'A' && s[2] <= 'Z'
	})
}

// Keep the original number as decimal text. Currency and asset precision,
// positivity and compatibility are evaluated later by the dry-run planner.
func archiveDecimal(s string) bool {
	if s == "" {
		return false
	}
	seenDot := false
	for i := range len(s) {
		c := s[i]
		if c == '.' && !seenDot && i > 0 && i < len(s)-1 {
			seenDot = true
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
func archiveTime(dest *time.Time) archiveField {
	return func(d *json.Decoder) bool {
		var raw string
		if !archiveText(&raw, 32, nil)(d) {
			return false
		}
		v, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil || !validTime(v) || v.UTC().Format(time.RFC3339Nano) != raw {
			return false
		}
		*dest = v.UTC()
		return true
	}
}
func archiveStatus(dest *int) archiveField {
	return func(d *json.Decoder) bool {
		t, err := d.Token()
		n, ok := t.(json.Number)
		if err != nil || !ok || len(n) > 3 {
			return false
		}
		v, err := strconv.Atoi(string(n))
		if err != nil || v < 0 || strconv.Itoa(v) != string(n) {
			return false
		}
		*dest = v
		return true
	}
}
func archiveOrder(d *json.Decoder) (Order, bool) {
	var o Order
	ok := archiveObject(d, map[string]archiveField{
		"group":        archiveID(&o.Group, 64, false),
		"trade_id":     archiveID(&o.TradeID, 128, false),
		"external_id":  archiveID(&o.ExternalID, 128, false),
		"method":       archiveMarketMethod(&o.Method, true),
		"fiat":         archiveFiat(&o.Fiat),
		"original":     archiveText(&o.Original, 50, archiveDecimal),
		"asset_amount": archiveText(&o.AssetAmount, 50, func(s string) bool { return s == "" || archiveDecimal(s) }),
		"status":       archiveStatus(&o.Status),
		"created_utc":  archiveTime(&o.Created),
		"expires_utc":  archiveTime(&o.Expires),
	})
	return o, ok
}
func archiveWallet(d *json.Decoder) (Wallet, bool) {
	var w Wallet
	ok := archiveObject(d, map[string]archiveField{
		"group":     archiveID(&w.Group, 64, false),
		"method":    archiveMarketMethod(&w.Method, false),
		"recipient": archiveID(&w.Recipient, 128, false),
		"enabled": func(d *json.Decoder) bool {
			t, err := d.Token()
			v, ok := t.(bool)
			if err != nil || !ok {
				return false
			}
			w.Enabled = v
			return true
		},
	})
	return w, ok
}
func archiveRate(d *json.Decoder) (RateSuggestion, bool) {
	var r RateSuggestion
	ok := archiveObject(d, map[string]archiveField{
		"method": archiveMarketMethod(&r.Method, false),
		"fiat":   archiveFiat(&r.Fiat),
		"syntax": archiveText(&r.Syntax, 32, func(s string) bool {
			if s != "" && (s[0] == '~' || s[0] == '+' || s[0] == '-') {
				s = s[1:]
			}
			return archiveDecimal(s)
		}),
	})
	return r, ok
}
func archiveSettings(d *json.Decoder, s *Snapshot) bool {
	return archiveObject(d, map[string]archiveField{
		"payment_timeout_seconds": archiveText(&s.TimeoutSeconds, 8, func(v string) bool {
			for i := range len(v) {
				if v[i] < '0' || v[i] > '9' {
					return false
				}
			}
			return true
		}),
		"rate_hints": func(d *json.Decoder) bool { return archiveReadArray(d, 100, &s.RateSuggestions, archiveRate) },
	})
}
