package fiatorder

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

const SavedTermsV1MaxBytes = 8192

// ErrSavedJSONV1 distinguishes the strict saved wire grammar from typed
// arithmetic/authority evidence validation. It never prints the saved value.
var ErrSavedJSONV1 = errors.New("invalid saved fixed-fiat JSON shape")

// This is the exact decoded-key schema for FixedTermsV1, not the case-folded
// field matching performed by encoding/json. Keep it aligned with the typed
// writer's canonical JSON tags. PostgreSQL JSONB may reorder keys and change
// whitespace; neither is part of the contract.
type fixedFiatJSONKind uint8

const (
	fixedFiatJSONString fixedFiatJSONKind = iota
	fixedFiatJSONInteger
	fixedFiatJSONOptionalNonEmptyString
)

type fixedFiatJSONField struct {
	kind   fixedFiatJSONKind
	object fixedFiatJSONObject
}

type fixedFiatJSONObject map[string]fixedFiatJSONField

var fixedFiatPairJSONV1 = fixedFiatJSONObject{
	"fiat":           {},
	"method":         {},
	"chain_id":       {kind: fixedFiatJSONInteger},
	"token_contract": {},
	"asset_decimals": {kind: fixedFiatJSONInteger},
	"rate_direction": {},
}

var fixedFiatTermsJSONV1 = fixedFiatJSONObject{
	"schema": {},
	"original_money": {object: fixedFiatJSONObject{
		"schema":   {},
		"currency": {},
		"minor":    {},
		"decimal":  {},
		"scale":    {kind: fixedFiatJSONInteger},
	}},
	"pair": {object: fixedFiatPairJSONV1},
	"quote_evidence": {object: fixedFiatJSONObject{
		"mode":                   {},
		"qualified_pair":         {object: fixedFiatPairJSONV1},
		"evidence_id":            {},
		"source":                 {},
		"source_revision":        {},
		"global_revision":        {},
		"project_revision":       {},
		"manual_actor":           {kind: fixedFiatJSONOptionalNonEmptyString},
		"raw_fiat_per_asset":     {},
		"applied_fiat_per_asset": {},
		"effective_at":           {},
		"received_at":            {},
		"evidence_valid_until":   {},
	}},
	"issued_at":          {},
	"source_fresh_until": {},
	"allocation": {object: fixedFiatJSONObject{
		"algorithm":        {},
		"policy_revision":  {},
		"base_asset":       {},
		"adjustment_asset": {},
		"payable_asset":    {},
		"payable_raw":      {},
		"adjustment_cents": {kind: fixedFiatJSONInteger},
	}},
}

func readFixedFiatJSONObject(dec *json.Decoder, shape fixedFiatJSONObject) bool {
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool, len(shape))
	for dec.More() {
		tok, err := dec.Token()
		key, ok := tok.(string)
		field, known := shape[key]
		if err != nil || !ok || !known || seen[key] {
			return false
		}
		seen[key] = true
		if field.object != nil {
			if !readFixedFiatJSONObject(dec, field.object) {
				return false
			}
			continue
		}
		// Reject null or composite values before typed decoding, including
		// "manual_actor":"" (which a canonical AUTO writer must omit).
		tok, err = dec.Token()
		if err != nil {
			return false
		}
		switch field.kind {
		case fixedFiatJSONString, fixedFiatJSONOptionalNonEmptyString:
			s, ok := tok.(string)
			if !ok || (field.kind == fixedFiatJSONOptionalNonEmptyString && s == "") {
				return false
			}
		case fixedFiatJSONInteger:
			// The later uint/int decoder checks integrality and range.
			if _, ok := tok.(json.Number); !ok {
				return false
			}
		default:
			return false
		}
	}
	tok, err = dec.Token()
	if err != nil || tok != json.Delim('}') {
		return false
	}
	for key, field := range shape {
		if field.kind != fixedFiatJSONOptionalNonEmptyString && !seen[key] {
			return false
		}
	}
	return true
}

// ReadSavedJSONV1 checks the exact saved representation and the immutable
// arithmetic/time facts at issuance. It does not qualify a source, establish
// tenant ownership, decide payment, or authorize an order or callback.
func ReadSavedJSONV1(raw string) (FixedTerms, error) {
	if len(raw) == 0 || len(raw) > SavedTermsV1MaxBytes || !utf8.ValidString(raw) {
		return FixedTerms{}, ErrSavedJSONV1
	}
	keys := json.NewDecoder(strings.NewReader(raw))
	keys.UseNumber()
	if !readFixedFiatJSONObject(keys, fixedFiatTermsJSONV1) {
		return FixedTerms{}, ErrSavedJSONV1
	}
	if _, err := keys.Token(); err != io.EOF {
		return FixedTerms{}, ErrSavedJSONV1
	}

	var dto FixedTermsV1
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&dto); err != nil {
		return FixedTerms{}, ErrSavedJSONV1
	}
	return ReadSavedV1(dto)
}
