// Package ethrail defines the immutable Ethereum mainnet USDT pilot profile.
package ethrail

import (
	"encoding/hex"
	"errors"
	"golang.org/x/crypto/sha3"
	"strings"
	"time"
)

const (
	Native       = "ethereum.eth"
	NativeAlias  = "ethereum.erc20"
	NativePolicy = "ethereum-native-micro-allocation-v1"
	NativeQuote  = "kraken-spot-eth-usd-eth-v1"
	USDT         = "usdt.erc20"
	USDC         = "usdc.erc20"
	USDCContract = "0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48"
	USDCQuote    = "kraken-spot-usdc-usd-eth-v1"
	USDTQuote    = "coinbase-exchange-usdt-usd-ticker-v1"
	USDTContract = "0xdac17f958d2ee523a2206206994597c13d831ec7"
	Network      = "ethereum-mainnet"
	Callback     = "epusdt-ethereum-v1"
	Policy       = "ethereum-token-cent-allocation-v1"
)

// Recipient returns canonical storage and EIP-55 display. Uniform case can
// be normalized; mixed case must already have the correct checksum.
func Recipient(s string) (raw, display string, err error) {
	invalid := errors.New("invalid Ethereum recipient")
	if len(s) != 42 || !strings.HasPrefix(s, "0x") {
		return "", "", invalid
	}
	if _, e := hex.DecodeString(s[2:]); e != nil {
		return "", "", invalid
	}
	raw = strings.ToLower(s)
	if strings.HasPrefix(raw, "0x000000000000000000000000000000000000") {
		return "", "", invalid
	}
	switch raw {
	case USDTContract, USDCContract, "0x000f3df6d732807ef1319fb7b8bb8522d0beac02", "0x0000f90827f1c53a10cb7a02335b175320002935", "0x00000961ef480eb55e80d19ad83579a64c007002", "0x0000bbddc7ce488642fb579f8b00f3a590007251":
		return "", "", invalid
	}
	h := sha3.NewLegacyKeccak256()
	h.Write([]byte(raw[2:]))
	sum := h.Sum(nil)
	b := []byte(raw[2:])
	for i, c := range b {
		d := sum[i/2]
		if i%2 == 0 {
			d >>= 4
		}
		if c >= 'a' && c <= 'f' && d&15 >= 8 {
			b[i] = c - 32
		}
	}
	display = "0x" + string(b)
	if s[2:] != strings.ToLower(s[2:]) && s[2:] != strings.ToUpper(s[2:]) && s != display {
		return "", "", invalid
	}
	return raw, display, nil
}

// Token describes one of the explicitly allowed Ethereum-mainnet assets.
type Token struct{ Method, Symbol, Contract, QuoteSource string }

func Lookup(method string) (Token, bool) {
	switch method {
	case Native:
		return Token{Native, "ETH", "", NativeQuote}, true
	case USDT:
		return Token{USDT, "USDT", USDTContract, USDTQuote}, true
	case USDC:
		return Token{USDC, "USDC", USDCContract, USDCQuote}, true
	default:
		return Token{}, false
	}
}
func Contract(addr string) (Token, bool) {
	switch addr {
	case USDTContract:
		return Lookup(USDT)
	case USDCContract:
		return Lookup(USDC)
	default:
		return Token{}, false
	}
}
func (t Token) QuoteMaxAge() time.Duration {
	if t.Method == USDC || t.Method == Native {
		return time.Minute
	}
	return 5 * time.Minute
}

// QuoteFresh is the time and source boundary shared by issue, cache and
// owner availability. It does not prove a valid amount or receiving watch.
func (t Token) QuoteFresh(source string, observed, at time.Time) bool {
	return t.QuoteSource != "" && source == t.QuoteSource && !observed.IsZero() &&
		!observed.After(at.Add(5*time.Second)) && !observed.Before(at.Add(-t.QuoteMaxAge()))
}

func Canonical(method string) string {
	if method == NativeAlias {
		return Native
	}
	return method
}
func (t Token) Decimals() int32 {
	if t.Method == Native {
		return 18
	}
	return 6
}
func (t Token) OfferDigits() int32 {
	if t.Method == Native {
		return 6
	}
	return 2
}
func (t Token) OfferScale() int64 {
	if t.Method == Native {
		return 1_000_000_000_000_000_000
	}
	return 1_000_000
}
func (t Token) StepRaw() int64 {
	if t.Method == Native {
		return 1_000_000_000_000
	}
	return 10_000
}
func (t Token) AmountPolicy() string {
	if t.Method == Native {
		return NativePolicy
	}
	return Policy
}
