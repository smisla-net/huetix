package merchant

import (
	"crypto/md5"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const paidV1MaxBody = 4096

var (
	paidV1Tx   = regexp.MustCompile("^0x[0-9a-f]{64}$")
	paidV1Addr = regexp.MustCompile("^0x[0-9a-fA-F]{40}$")
	paidV1Sig  = regexp.MustCompile("^[0-9a-f]{32}$")
	errPaidV1  = errors.New("invalid paid-v1 delivery or trusted invoice")
)

// PaidV1Delivery is a parsed but unverified legacy callback. Its bytes are
// fingerprinted before decoding; only the untrusted lookup hint is exposed.
type PaidV1Delivery struct {
	trade, external, recipient, amount, actual, tx string
	signature                                      [md5.Size]byte
	fingerprint                                    [sha256.Size]byte
}

func (PaidV1Delivery) Format(state fmt.State, _ rune) {
	_, _ = io.WriteString(state, "merchant.PaidV1Delivery(unverified)")
}

// TradeIDHint is not authenticated and must only be used for looking up a
// saved order within the endpoint's already selected project.
func (d PaidV1Delivery) TradeIDHint() string { return d.trade }

// PaidV1Binding belongs to the trusted endpoint's project and a previously
// committed exact USD/USDT-BSC v1 order, not to the incoming JSON. Resolve the
// signing key by that saved order's independently confirmed frozen version.
type PaidV1Binding struct {
	ProjectID  string
	KeyVersion int64
	SigningKey []byte
	Saved      Order
}

func (PaidV1Binding) Format(state fmt.State, _ rune) {
	_, _ = io.WriteString(state, "merchant.PaidV1Binding(configured)")
}

// PaidV1Event is verified evidence for the caller's selected project. It is
// not a store credit, a replay decision, or a gateway acknowledgement.
type PaidV1Event struct {
	ProjectID       string
	TradeID         string
	ExternalOrderID string
	TxHash          string
	WireSHA256      string
}

// ReadPaidV1 consumes at most 4097 request-body bytes, without closing,
// rewinding or modifying the body. Call it on the merchant's dedicated HTTPS
// route after choosing its trusted project. It does not verify signatures or
// decide TLS/host routing. Only the stock uncompressed JSON POST is accepted.
func ReadPaidV1(r *http.Request) (PaidV1Delivery, error) {
	var zero PaidV1Delivery
	raw, ok := readPaidBody(r)
	if !ok {
		return zero, errPaidV1
	}
	m := strictPacket(raw)
	dataString := func(key string) string { s, _ := m[key].(string); return s }
	d := PaidV1Delivery{
		trade: dataString("trade_id"), external: dataString("order_id"),
		recipient: dataString("token"), actual: dataString("actual_amount"),
		tx: dataString("block_transaction_id"), fingerprint: sha256.Sum256(raw),
	}
	original, _ := m["amount"].(json.Number)
	status, _ := m["status"].(json.Number)
	d.amount = original.String()
	sig := dataString("signature")
	amount, usdOK := paidV1Decimal(d.amount, 2)
	actual, assetOK := paidV1Decimal(d.actual, 18)
	if len(m) != 8 || !wireTradeID.MatchString(d.trade) || !validRef(d.external) ||
		!paidV1Addr.MatchString(d.recipient) || d.recipient == "0x"+strings.Repeat("0", 40) ||
		!paidV1Tx.MatchString(d.tx) || d.tx == "0x"+strings.Repeat("0", 64) ||
		!usdOK || amount != d.amount || !assetOK || actual != d.actual ||
		status.String() != "2" || !paidV1Sig.MatchString(sig) {
		return zero, errPaidV1
	}
	wireSig, err := hex.DecodeString(sig)
	if err != nil {
		return zero, errPaidV1
	}
	copy(d.signature[:], wireSig)
	return d, nil
}

func paidV1Headers(h http.Header) bool {
	types := 0
	for name, values := range h {
		switch {
		case strings.EqualFold(name, "Content-Type"):
			if len(values) != 1 || values[0] != "application/json" {
				return false
			}
			types++
		case strings.EqualFold(name, "Content-Encoding"):
			return false
		}
	}
	return types == 1
}

func paidV1Decimal(s string, scale int) (string, bool) {
	if len(s) > 80 || !positiveMoney(wireMoney, s) {
		return "", false
	}
	whole, frac, _ := strings.Cut(s, ".")
	if len(frac) > scale {
		return "", false
	}
	frac = strings.TrimRight(frac, "0")
	if frac != "" {
		return whole + "." + frac, true
	}
	return whole, true
}

// Verify checks the legacy EPUSDT signature and exact trusted saved order.
// The v1 signature covers canonical fields, not the JSON bytes or the project
// and key version. Keep distinct shop secrets and scoped order lookups. For
// replay decisions use WireSHA256 and the merchant's own durable credit record.
// Do not return HTTP 200 solely because verification succeeded.
func (d PaidV1Delivery) Verify(b PaidV1Binding) (PaidV1Event, error) {
	var zero PaidV1Event
	s := b.Saved
	amount, usdOK := paidV1Decimal(s.Money, 2)
	actual, assetOK := paidV1Decimal(s.Amount, 18)
	key := b.SigningKey
	if !projectPattern.MatchString(b.ProjectID) || b.KeyVersion <= 0 ||
		len(key) == 0 || len(key) > 4096 || !utf8.Valid(key) ||
		strings.TrimFunc(string(key), func(r rune) bool {
			return unicode.IsSpace(r) || r >= 0x1c && r <= 0x1f
		}) == "" ||
		d.trade == "" || s.TradeID != d.trade || s.ExternalOrderID != d.external ||
		s.Address != d.recipient || !usdOK || amount != d.amount || !assetOK || actual != d.actual ||
		s.Fiat != "USD" || s.Crypto != "USDT" || s.TradeType != defaultMethod ||
		s.ChainID == nil || *s.ChainID != 56 || s.TokenContract == nil ||
		!strings.EqualFold(*s.TokenContract, manualFiatContract) ||
		(s.Decimals != nil && *s.Decimals != 18) || s.PaymentContract != nil ||
		s.Memo != nil || (s.MemoRequired != nil && *s.MemoRequired) {
		return zero, errPaidV1
	}
	whole, frac, _ := strings.Cut(actual, ".")
	raw := strings.TrimLeft(whole+frac+strings.Repeat("0", 18-len(frac)), "0")
	if len(raw) > len(manualFiatMaxRaw) ||
		(len(raw) == len(manualFiatMaxRaw) && raw > manualFiatMaxRaw) ||
		(s.AmountRaw != nil && *s.AmountRaw != raw) {
		return zero, errPaidV1
	}

	// Flat EPUSDT uses sorted, decoded k=v fields with the saved key appended.
	// MD5 is used here for compatibility with this legacy profile.
	h := md5.New()
	_, _ = io.WriteString(h, "actual_amount="+d.actual+"&amount="+d.amount+
		"&block_transaction_id="+d.tx+"&order_id="+d.external+
		"&status=2&token="+d.recipient+"&trade_id="+d.trade)
	_, _ = h.Write(key)
	if subtle.ConstantTimeCompare(h.Sum(nil), d.signature[:]) != 1 {
		return zero, errPaidV1
	}
	return PaidV1Event{
		ProjectID: b.ProjectID, TradeID: d.trade, ExternalOrderID: d.external,
		TxHash: d.tx, WireSHA256: hex.EncodeToString(d.fingerprint[:]),
	}, nil
}

func readPaidBody(r *http.Request) ([]byte, bool) {
	if r == nil || r.Method != http.MethodPost || r.Body == nil ||
		r.ContentLength > paidV1MaxBody || !paidV1Headers(r.Header) {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, paidV1MaxBody+1))
	if err != nil || len(raw) == 0 || len(raw) > paidV1MaxBody ||
		(r.ContentLength >= 0 && r.ContentLength != int64(len(raw))) {
		return nil, false
	}
	return raw, true
}
