// Package merchant contains independent flat EPUSDT oracles for synthetic
// merchant tests and qualification receivers.
package merchant

import (
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
)

var errFlatFields = errors.New("invalid synthetic EPUSDT fields or key")

// VerifyFlatSignature checks the supplied tag in constant time. The caller
// validates the profile, JSON shape and saved invoice before accepting payment.
func VerifyFlatSignature(fields map[string]any, key string, received any) bool {
	tag, ok := received.(string)
	if !ok || len(tag) != md5.Size*2 {
		return false
	}
	expected, err := FlatFixtureSignature(fields, key)
	return err == nil && subtle.ConstantTimeCompare([]byte(tag), []byte(expected)) == 1
}

// FlatFixtureSignature computes a tag for synthetic fixture construction.
// Callers supply parsed scalar values and exact numeric text (json.Number),
// including intentionally invalid profile values when testing parser rejection.
func FlatFixtureSignature(fields map[string]any, key string) (string, error) {
	if key == "" {
		return "", errFlatFields
	}
	message, err := flatMessage(fields)
	if err != nil {
		return "", err
	}
	digest := md5.New()
	if _, err := io.WriteString(digest, message); err != nil {
		return "", err
	}
	if _, err := io.WriteString(digest, key); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func flatMessage(fields map[string]any) (string, error) {
	names := make([]string, 0, len(fields))
	for name := range fields {
		if name != "signature" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		var value string
		switch field := fields[name].(type) {
		case nil:
			continue
		case string:
			if field == "" {
				continue
			}
			value = field
		case json.Number:
			value = field.String()
		case int:
			value = strconv.Itoa(field)
		case uint32:
			value = strconv.FormatUint(uint64(field), 10)
		default:
			return "", errFlatFields
		}
		parts = append(parts, name+"="+value)
	}
	return strings.Join(parts, "&"), nil
}
