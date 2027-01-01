package usdcstore

import (
	"math/big"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/internal/paidwire"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

// freezeUSDC is called at most on a newly entitled effect, never on retry.
// This is a distinct opt-in typed wire; BSC USDT/TON signatures are untouched.
func freezeUSDC(p payable, recipient string, k settlement.Key) ([]byte, error) {
	eventID, err := k.ID()
	_, priceOK := positiveDecimal(p.usd, 32, 2)
	units, amountOK := positiveDecimal(p.amount, 80, 18)
	if err != nil || !priceOK || !amountOK || !externalID(p.external) || !externalID(p.project) ||
		!externalID(p.trade) || !nonzero(recipient, 20) || p.version < 1 || !callbackDestination(p.destination) ||
		len(p.key) < 16 || len(p.key) > 256 || strings.TrimSpace(p.key) == "" || !utf8.ValidString(p.key) ||
		strings.IndexFunc(p.key, unicode.IsControl) >= 0 {
		return nil, settlement.ErrInvalid
	}
	units.Mul(units, big.NewRat(1_000_000_000_000_000_000, 1))
	if !units.IsInt() || units.Num().BitLen() > 256 || units.Num().String() != p.raw {
		return nil, settlement.ErrInvalid
	}
	body, err := paidwire.BSCUSDC(paidwire.Payment{
		TradeID: p.trade, OrderID: p.external, USD: minimalDecimal(p.usd), Actual: minimalDecimal(p.amount),
		Recipient: recipient, TxID: k.TxHash,
	}, p.raw, eventID, Contract, []byte(p.key))
	if err != nil {
		return nil, settlement.ErrInvalid
	}
	return body, nil
}

func minimalDecimal(s string) string {
	if strings.Contains(s, ".") {
		return strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
	}
	return s
}

// Repeat the stock sender's static envelope constraints; the shared HTTPS
// worker still owns real DNS, IP, TLS and delivery qualification.
func callbackDestination(raw string) bool {
	if len(raw) == 0 || len(raw) > 2048 || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "#?\\") {
		return false
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Host == "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	h := u.Hostname()
	if !strings.Contains(h, ".") || len(h) > 253 || strings.HasSuffix(h, ".") {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return false
	}
	if u.Host != h && u.Host != net.JoinHostPort(h, "443") {
		return false
	}
	for _, part := range strings.Split(h, ".") {
		if len(part) < 1 || len(part) > 63 || part[0] == '-' || part[len(part)-1] == '-' {
			return false
		}
		for _, ch := range part {
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-') {
				return false
			}
		}
	}
	return true
}
