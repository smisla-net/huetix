package ethnative

import (
	"encoding/hex"
	"encoding/json"
	"math/big"
	"strconv"
	"strings"

	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"golang.org/x/crypto/sha3"
)

// MaxDelegatedTraceResult bounds a single trusted prestateTracer result, not
// a block or a trace history. The transport must also bound the HTTP envelope.
const MaxDelegatedTraceResult = 256 << 10

// VerifyDelegatedNetCredit checks only the result of Geth prestateTracer with
// diffMode:true, disableCode:false and disableStorage:true. GetResult returns
// {pre,post}: for modified accounts pre includes existing code and balance;
// post contains changed fields, not a complete account. Missing balance is
// never treated as zero. The expected code is the invoice profile's pinned
// EIP-7702 designator, NOT an implementation address learned from this trace.
//
// The caller must separately bind this result to one finalized successful
// direct, non-self, no-authorization, chain-1 transaction, its receipt and
// inclusion, an eligible non-beneficiary receiver, and its exact gross value.
// A positive result proves only the exact receiver balance delta for this
// transaction under that trusted source. It is not a settlement primitive.
// False,nil is affirmative evidence outside this profile. An error means no
// usable proof: keep the obligation retryable, never advance past it as paid
// or as a proven nonpayment.
func VerifyDelegatedNetCredit(result []byte, recipient, pinnedCode, expectedWei string) (bool, error) {
	balances, err := parseDelegatedNetCredit(result, recipient, pinnedCode, expectedWei)
	return balances != nil, err
}

type delegatedBalances struct{ before, after string }

func parseDelegatedNetCredit(result []byte, recipient, pinnedCode, expectedWei string) (*delegatedBalances, error) {
	to, ok := ordinaryAddress(recipient)
	if !ok || to != recipient || !delegationCode(pinnedCode) || len(expectedWei) == 0 || len(expectedWei) > 78 || expectedWei[0] == '0' {
		return nil, ethsource.ErrInvalid
	}
	want, ok := new(big.Int).SetString(expectedWei, 10)
	if !ok || want.Sign() <= 0 || want.BitLen() > 256 || want.String() != expectedWei {
		return nil, ethsource.ErrInvalid
	}
	if len(result) > MaxDelegatedTraceResult {
		return nil, ethsource.ErrRangeLimit
	}
	if !uniqueRPC(result) {
		return nil, evidence("ambiguous delegated trace")
	}
	phases, ok := diffObject(result)
	if !ok || len(phases) != 2 || phases["pre"] == nil || phases["post"] == nil {
		return nil, evidence("delegated trace phases")
	}
	before, err := diffReceiver(phases["pre"], to)
	if err != nil {
		return nil, err
	}
	after, err := diffReceiver(phases["post"], to)
	if err != nil {
		return nil, err
	}
	// A missing account/field is inconclusive: the provider could be using a
	// different tracer configuration or eliding fields. Don't infer a zero,
	// an undelegated wallet, or a permanent nonpayment.
	if before.balance == nil || before.code == "" || after.balance == nil {
		return nil, evidence("missing delegated receiver evidence")
	}
	if before.balance.Cmp(after.balance) == 0 {
		return nil, evidence("unchanged delegated balance in diff")
	}
	if before.code != pinnedCode {
		return nil, nil
	}
	if after.code != "" || after.codeHash != "" {
		// In diff mode code/codeHash appear in post only for a mutation.
		// Repeating the previous value contradicts the requested encoding.
		if after.code == before.code || after.codeHash == codeDigest(before.code) {
			return nil, evidence("contradictory delegated code diff")
		}
		return nil, nil
	}
	if new(big.Int).Sub(after.balance, before.balance).Cmp(want) != 0 {
		return nil, nil
	}
	return &delegatedBalances{before.balance.String(), after.balance.String()}, nil
}

func delegationCode(s string) bool {
	return len(s) == 48 && strings.HasPrefix(s, "0xef0100") && canonicalData(s) && s[8:] != strings.Repeat("0", 40)
}

func canonicalData(s string) bool {
	return len(s) >= 2 && len(s)%2 == 0 && s[:2] == "0x" && hexdigits(s[2:]) && strings.ToLower(s) == s
}

func codeDigest(code string) string {
	// Called only with validated canonical DATA.
	b, _ := hex.DecodeString(code[2:])
	h := sha3.NewLegacyKeccak256()
	h.Write(b)
	return "0x" + hex.EncodeToString(h.Sum(nil))
}

type diffAccount struct {
	balance        *big.Int
	code, codeHash string
}

func diffObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	err := json.Unmarshal(raw, &fields)
	return fields, err == nil && fields != nil
}

func diffString(raw json.RawMessage) (string, bool) {
	// All supported wire strings are literal hex ASCII. Escapes are neither
	// emitted by Geth nor necessary for representing these values.
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return "", false
	}
	return string(raw[1 : len(raw)-1]), true
}

func diffReceiver(raw json.RawMessage, recipient string) (diffAccount, error) {
	accounts, ok := diffObject(raw)
	if !ok {
		return diffAccount{}, evidence("delegated trace accounts")
	}
	var out diffAccount
	for addr, raw := range accounts {
		if a, ok := hexFixed(addr, 20); !ok || a != addr {
			return diffAccount{}, evidence("delegated trace address")
		}
		fields, ok := diffObject(raw)
		if !ok || len(fields) == 0 {
			return diffAccount{}, evidence("delegated trace account")
		}
		var account diffAccount
		for k, raw := range fields {
			s, quoted := diffString(raw)
			switch k {
			case "balance":
				if !quoted || !hexQty(s, 64) || strings.ToLower(s) != s {
					return diffAccount{}, evidence("delegated balance quantity")
				}
				account.balance, _ = new(big.Int).SetString(s[2:], 16)
			case "code":
				if !quoted || !canonicalData(s) {
					return diffAccount{}, evidence("delegated code data")
				}
				account.code = s
			case "codeHash":
				if h, ok := hexFixed(s, 32); !quoted || !ok || h != s {
					return diffAccount{}, evidence("delegated code hash")
				}
				account.codeHash = s
			case "nonce":
				v, err := strconv.ParseUint(string(raw), 10, 64)
				if err != nil || strconv.FormatUint(v, 10) != string(raw) {
					return diffAccount{}, evidence("delegated account nonce")
				}
			default:
				// No storage is requested in this bounded source profile.
				return diffAccount{}, evidence("unexpected delegated trace field")
			}
		}
		if account.code != "" && account.codeHash != "" && codeDigest(account.code) != account.codeHash {
			return diffAccount{}, evidence("delegated code hash mismatch")
		}
		if addr == recipient {
			out = account
		}
	}
	return out, nil
}
