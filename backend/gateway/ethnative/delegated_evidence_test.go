package ethnative

import (
	"errors"
	"math/big"
	"strings"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

const (
	diffTo       = "0xbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	diffDelegate = "0xef01001234567890abcdef1234567890abcdef12345678"
	diffForeign  = "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

func diffWire(pre, post string) string {
	return `{"pre":{"` + diffForeign + `":{"nonce":7,"balance":"0x1234"},"` + diffTo + `":` + pre + `},"post":{"` + diffTo + `":` + post + `}}`
}

func TestDelegatedNetCredit(t *testing.T) {
	pre := `{"balance":"0x0","code":"` + diffDelegate + `","nonce":1}`
	post := `{"balance":"0x10"}`
	positive := diffWire(pre, post)
	other := strings.Replace(diffDelegate, "1234", "aaaa", 1)
	max := strings.Repeat("f", 64)
	maxWei, _ := new(big.Int).SetString(max, 16)
	for _, tc := range []struct {
		name, wire, want string
		ok               bool
		err              error
	}{
		{"zero-before", positive, "16", true, nil},
		{"positive-nonzero-pre", diffWire(strings.Replace(pre, "0x0", "0x1", 1), post), "15", true, nil},
		{"max-uint256", diffWire(pre, `{"balance":"0x`+max+`"}`), maxWei.String(), true, nil},
		{"crosses-64-bits", diffWire(strings.Replace(pre, "0x0", "0xffffffffffffffff", 1), `{"balance":"0x10000000000000000"}`), "1", true, nil},
		{"current-Geth-optional-codeHash", diffWire(strings.Replace(pre, `,"nonce"`, `,"codeHash":"`+codeDigest(diffDelegate)+`","nonce"`, 1), post), "16", true, nil},
		{"undercredited", positive, "17", false, nil},
		{"extra-wei", positive, "15", false, nil},
		{"debit", diffWire(strings.Replace(pre, "0x0", "0x11", 1), post), "1", false, nil},
		{"unchanged-balance-contradicts-diff", diffWire(pre, `{"balance":"0x0"}`), "1", false, ethsource.ErrEvidence},
		{"other-delegation", strings.Replace(positive, diffDelegate, other, 1), "16", false, nil},
		{"undelegated-explicit-empty", strings.Replace(positive, diffDelegate, "0x", 1), "16", false, nil},
		{"arbitrary-contract", strings.Replace(positive, diffDelegate, "0x5b00", 1), "16", false, nil},
		{"post-redelegated", diffWire(pre, `{"balance":"0x10","code":"`+other+`"}`), "16", false, nil},
		{"post-cleared", diffWire(pre, `{"balance":"0x10","code":"0x"}`), "16", false, nil},
		{"post-codeHash-changed", diffWire(pre, `{"balance":"0x10","codeHash":"0x`+strings.Repeat("9", 64)+`"}`), "16", false, nil},
		{"same-code-in-post-contradicts-diff", diffWire(pre, `{"balance":"0x10","code":"`+diffDelegate+`"}`), "16", false, ethsource.ErrEvidence},
		{"same-codeHash-in-post-contradicts-diff", diffWire(pre, `{"balance":"0x10","codeHash":"`+codeDigest(diffDelegate)+`"}`), "16", false, ethsource.ErrEvidence},
		{"malformed-codeHash", diffWire(pre, `{"balance":"0x10","codeHash":"0x1234"}`), "16", false, ethsource.ErrEvidence},
		{"inconsistent-codeHash", diffWire(strings.Replace(pre, `,"nonce"`, `,"codeHash":"0x`+strings.Repeat("0", 64)+`","nonce"`, 1), post), "16", false, ethsource.ErrEvidence},
		{"missing-before-balance", diffWire(`{"code":"`+diffDelegate+`"}`, post), "16", false, ethsource.ErrEvidence},
		{"missing-before-code", diffWire(`{"balance":"0x0"}`, post), "16", false, ethsource.ErrEvidence},
		{"missing-after-balance", diffWire(pre, `{"nonce":3}`), "16", false, ethsource.ErrEvidence},
		{"absent-post-account", strings.Replace(positive, `"post":{"`+diffTo, `"post":{"`+diffForeign, 1), "16", false, ethsource.ErrEvidence},
		{"null-balance", diffWire(pre, `{"balance":null}`), "16", false, ethsource.ErrEvidence},
		{"overflow", diffWire(pre, `{"balance":"0x1`+strings.Repeat("0", 64)+`"}`), "16", false, ethsource.ErrEvidence},
		{"padded", diffWire(pre, `{"balance":"0x010"}`), "16", false, ethsource.ErrEvidence},
		{"uppercase-hex", diffWire(pre, `{"balance":"0xA"}`), "10", false, ethsource.ErrEvidence},
		{"duplicate-top", strings.Replace(positive, `"pre":`, `"pre":{},"pre":`, 1), "16", false, ethsource.ErrEvidence},
		{"duplicate-account", strings.Replace(positive, diffForeign, diffTo, 1), "16", false, ethsource.ErrEvidence},
		{"case-alias-duplicate", strings.Replace(positive, `"balance":"0x10"`, `"balance":"0x10","BALANCE":"0x1"`, 1), "16", false, ethsource.ErrEvidence},
		{"duplicate-foreign", strings.Replace(positive, `"nonce":7`, `"nonce":7,"nonce":7`, 1), "16", false, ethsource.ErrEvidence},
		{"wrong-field-case", diffWire(pre, `{"Balance":"0x10"}`), "16", false, ethsource.ErrEvidence},
		{"inexact-account-key", strings.Replace(positive, diffForeign, "0x"+strings.Repeat("A", 40), 1), "16", false, ethsource.ErrEvidence},
		{"unexpected-storage", diffWire(pre, `{"balance":"0x10","storage":{}}`), "16", false, ethsource.ErrEvidence},
		{"invalid-nonce", strings.Replace(positive, `"nonce":7`, `"nonce":7.0`, 1), "16", false, ethsource.ErrEvidence},
		{"trailing-json", positive + "{}", "16", false, ethsource.ErrEvidence},
		{"json-rpc-envelope", `{"result":` + positive + `}`, "16", false, ethsource.ErrEvidence},
		{"range-cap", strings.Repeat(" ", MaxDelegatedTraceResult+1), "16", false, ethsource.ErrRangeLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := VerifyDelegatedNetCredit([]byte(tc.wire), diffTo, diffDelegate, tc.want)
			if got != tc.ok || !errors.Is(err, tc.err) {
				t.Fatalf("got (%v,%v); want (%v,%v)", got, err, tc.ok, tc.err)
			}
		})
	}
	if got := codeDigest("0x"); got != "0xc5d2460186f7233c927e7db2dcc703c0e500b653ca82273b7bfad8045d85a470" {
		t.Fatalf("not Ethereum keccak: %s", got)
	}
}

func TestDelegatedNetCreditInvalidProfile(t *testing.T) {
	for _, tc := range [][3]string{
		{diffTo, diffDelegate, "+1"}, {diffTo, diffDelegate, "01"}, {diffTo, diffDelegate, "0"}, {diffTo, diffDelegate, "-1"}, {diffTo, diffDelegate, "1.0"}, {diffTo, diffDelegate, strings.Repeat("9", 78)},
		{diffTo, "0xef0100" + strings.Repeat("0", 40), "1"}, {diffTo, diffDelegate + "00", "1"}, {diffTo, "0xee" + diffDelegate[4:], "1"},
		{"0x" + strings.Repeat("0", 40), diffDelegate, "1"}, {"0x" + strings.Repeat("B", 40), diffDelegate, "1"},
	} {
		if ok, err := VerifyDelegatedNetCredit(nil, tc[0], tc[1], tc[2]); ok || !errors.Is(err, ethsource.ErrInvalid) {
			t.Fatalf("profile %q: %v %v", tc, ok, err)
		}
	}
}
