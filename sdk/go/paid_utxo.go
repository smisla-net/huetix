package merchant

import (
	"context"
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
	"strconv"
	"strings"
	"unicode/utf8"
)

var (
	paidUTXOTx  = regexp.MustCompile("^[0-9a-f]{64}$")
	errPaidUTXO = errors.New("invalid Bitcoin or Litecoin payment delivery or binding")
)

// PaidUTXOBinding comes from the merchant's saved invoice. SigningKey is
// the Huetix callback secret for the saved version, never a wallet key.
type PaidUTXOBinding struct {
	ProjectID  string
	KeyVersion int64
	SigningKey []byte `json:"-"`
	Saved      Order
}

func (PaidUTXOBinding) Format(w fmt.State, _ rune) {
	_, _ = io.WriteString(w, "merchant.PaidUTXOBinding(configured)")
}

// PaidUTXOCredit identifies one verified output and the exact invoice.
// EventID includes the network and output index. WireSHA256 binds a retry
// to the original HTTP body even though the signature covers field values.
type PaidUTXOCredit struct {
	ProjectID, TradeID, ExternalOrderID string
	Network, TradeType, Crypto          string
	TxHash, EventID                     string
	Vout                                uint32
	Recipient, USD, Amount, AmountRaw   string
	WireSHA256                          string
	KeyVersion                          int64
}

// PaidUTXODelivery exposes only a lookup hint before verification.
type PaidUTXODelivery struct {
	credit    PaidUTXOCredit
	signature [md5.Size]byte
}

func (PaidUTXODelivery) Format(w fmt.State, _ rune) {
	_, _ = io.WriteString(w, "merchant.PaidUTXODelivery(unverified)")
}

// TradeIDHint must only be used inside the project selected by the endpoint.
func (d PaidUTXODelivery) TradeIDHint() string { return d.credit.TradeID }

// ReadPaidUTXO consumes one uncompressed stock JSON POST of at most 4096
// bytes. Call Verify before using any data. Only mainnet transparent
// Bitcoin and Litecoin invoices with eight decimal places are supported.
func ReadPaidUTXO(r *http.Request) (PaidUTXODelivery, error) {
	raw, ok := readPaidBody(r)
	if !ok {
		return PaidUTXODelivery{}, errPaidUTXO
	}
	m := strictPacket(raw)
	text := func(name string) string { v, _ := m[name].(string); return v }
	usd, _ := m["amount"].(json.Number)
	c := PaidUTXOCredit{
		ProjectID: text("project_id"), TradeID: text("trade_id"), ExternalOrderID: text("order_id"),
		Network: text("network"), TradeType: text("trade_type"), Crypto: text("crypto"),
		TxHash: text("tx_hash"), EventID: text("event_id"), Recipient: text("token"),
		USD: usd.String(), Amount: text("actual_amount"), AmountRaw: text("actual_amount_raw"),
	}
	index := text("vout")
	n, err := strconv.ParseUint(index, 10, 32)
	if len(m) != 17 || m["status"] != json.Number("2") || m["decimals"] != json.Number("8") ||
		!projectPattern.MatchString(c.ProjectID) || !wireTradeID.MatchString(c.TradeID) || !validRef(c.ExternalOrderID) ||
		!paidUTXOTx.MatchString(c.TxHash) || c.TxHash == strings.Repeat("0", 64) || text("block_transaction_id") != c.TxHash ||
		err != nil || strconv.FormatUint(n, 10) != index || c.EventID != c.Network+":"+c.TxHash+":"+index ||
		!c.validTerms() || !paidV1Sig.MatchString(text("signature")) {
		return PaidUTXODelivery{}, errPaidUTXO
	}
	c.Vout = uint32(n)
	sum := sha256.Sum256(raw)
	c.WireSHA256 = hex.EncodeToString(sum[:])
	sig, _ := hex.DecodeString(text("signature"))
	d := PaidUTXODelivery{credit: c}
	copy(d.signature[:], sig)
	return d, nil
}

func (c PaidUTXOCredit) validTerms() bool {
	p, ok := mainUTXONetwork(c.Network)
	return ok && c.TradeType == p.method && c.Crypto == p.asset && validUTXORecipient(p.hrp, c.Recipient) &&
		validUTXOMoney(c.USD, c.Amount, c.AmountRaw, 1, p.maxAtoms)
}

func validUTXOMoney(money, amount, raw string, minimum, maximum uint64) bool {
	usd, ok := paidV1Decimal(money, 2)
	value, valid := paidV1Decimal(amount, 8)
	atoms, err := strconv.ParseUint(raw, 10, 64)
	if !ok || usd != money || !positiveMoney(usdPattern, usd) || !valid || value != amount ||
		err != nil || atoms < minimum || atoms > maximum {
		return false
	}
	whole, frac, _ := strings.Cut(value, ".")
	return strings.TrimLeft(whole+frac+strings.Repeat("0", 8-len(frac)), "0") == raw
}

// The installed receiver accepts only lowercase SegWit v0, 20-byte
// programs. Check the Bech32 checksum over the HRP and all 39 symbols.
func validUTXORecipient(hrp, address string) bool {
	return utxoRecipientScript(hrp, address) != ""
}

// Decode the same 32 five-bit symbols checked by the checksum into the
// 20-byte witness program. No wallet or network requests are involved.
func utxoRecipientScript(hrp, address string) string {
	if len(address) != len(hrp)+40 || !strings.HasPrefix(address, hrp+"1q") {
		return ""
	}
	check := uint32(1)
	push := func(v uint32) {
		top := check >> 25
		check = (check&0x1ffffff)<<5 ^ v
		for i, g := range [...]uint32{0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3} {
			if top&(1<<i) != 0 {
				check ^= g
			}
		}
	}
	for _, ch := range hrp {
		push(uint32(ch) >> 5)
	}
	push(0)
	for _, ch := range hrp {
		push(uint32(ch) & 31)
	}
	var program [20]byte
	var acc uint32
	bits, out := 0, 0
	for i, ch := range address[len(hrp)+1:] {
		v := strings.IndexRune("qpzry9x8gf2tvdw0s3jn54khce6mua7l", ch)
		if v < 0 {
			return ""
		}
		push(uint32(v))
		if i > 0 && i <= 32 {
			acc = acc<<5 | uint32(v)
			bits += 5
			if bits >= 8 {
				bits -= 8
				program[out] = byte(acc >> bits)
				out++
			}
		}
	}
	if check != 1 || bits != 0 || out != len(program) {
		return ""
	}
	return "0014" + hex.EncodeToString(program[:])
}

// Verify binds the stock FreezeUTXO fields to one saved invoice and
// callback version. It does not credit an account or acknowledge delivery.
func (d PaidUTXODelivery) Verify(b PaidUTXOBinding) (PaidUTXOCredit, error) {
	c, s := d.credit, b.Saved
	usd, ok := paidV1Decimal(s.Money, 2)
	amount, valid := paidV1Decimal(s.Amount, 8)
	contract := map[string]string{"bitcoin.btc": "bitcoin-v1", "litecoin.ltc": "litecoin-v1"}[c.TradeType]
	if c.TradeID == "" || b.ProjectID != c.ProjectID || b.KeyVersion <= 0 ||
		len(b.SigningKey) < 16 || len(b.SigningKey) > 4096 || !utf8.Valid(b.SigningKey) || strings.TrimSpace(string(b.SigningKey)) == "" ||
		s.TradeID != c.TradeID || s.ExternalOrderID != c.ExternalOrderID || s.Address != c.Recipient ||
		s.TradeType != c.TradeType || s.Network == nil || *s.Network != c.Network || s.Crypto != c.Crypto ||
		s.PaymentContract == nil || *s.PaymentContract != contract || s.Fiat != "USD" || s.RateUnit != "USD/"+c.Crypto ||
		s.Decimals == nil || *s.Decimals != 8 || s.ChainID != nil || s.TokenContract != nil || s.Memo != nil ||
		s.MemoRequired == nil || *s.MemoRequired || !ok || usd != c.USD || !valid || amount != c.Amount ||
		s.AmountRaw == nil || *s.AmountRaw != c.AmountRaw {
		return PaidUTXOCredit{}, errPaidUTXO
	}
	// Legacy EPUSDT compatibility only. Values are signed literally in
	// lexical field order, including any & and = in the merchant order ID.
	h := md5.New()
	_, _ = io.WriteString(h, "actual_amount="+c.Amount+"&actual_amount_raw="+c.AmountRaw+"&amount="+c.USD+
		"&block_transaction_id="+c.TxHash+"&crypto="+c.Crypto+"&decimals=8&event_id="+c.EventID+
		"&network="+c.Network+"&order_id="+c.ExternalOrderID+"&project_id="+c.ProjectID+
		"&status=2&token="+c.Recipient+"&trade_id="+c.TradeID+"&trade_type="+c.TradeType+
		"&tx_hash="+c.TxHash+"&vout="+strconv.FormatUint(uint64(c.Vout), 10))
	_, _ = h.Write(b.SigningKey)
	if subtle.ConstantTimeCompare(h.Sum(nil), d.signature[:]) != 1 {
		return PaidUTXOCredit{}, errPaidUTXO
	}
	c.KeyVersion = b.KeyVersion
	return c, nil
}

// PaidUTXOCommitReceipt must describe the committed effect read back from
// the merchant's store. Use PaidV1CommitNew or PaidV1CommitExactReplay.
type PaidUTXOCommitReceipt struct {
	Credit      PaidUTXOCredit
	Kind        PaidV1CommitKind
	EffectCount uint8
}

// PaidUTXOHandlerConfig selects the project from trusted endpoint settings.
// LookupSaved must scope the untrusted trade hint to that project. CommitPaid
// must atomically recheck the saved terms and key version, enforce unique
// output and project/trade, and persist the receipt and credit together.
type PaidUTXOHandlerConfig struct {
	HTTPSAuthority, Path, ProjectID string
	LookupSaved                     func(ctx context.Context, projectID, tradeID string) (PaidUTXOBinding, error)
	CommitPaid                      func(context.Context, PaidUTXOCredit) (PaidUTXOCommitReceipt, error)
}

// NewPaidUTXOHandler accepts the exact configured direct HTTPS route. Only
// an exact, single durable effect qualifies for the stock HTTP 200 response.
func NewPaidUTXOHandler(cfg PaidUTXOHandlerConfig) (http.Handler, error) {
	if cfg.LookupSaved == nil || cfg.CommitPaid == nil {
		return nil, errPaidUTXO
	}
	handler, ok := paidEndpoint(cfg.HTTPSAuthority, cfg.Path, cfg.ProjectID, func(w http.ResponseWriter, r *http.Request) {
		d, err := ReadPaidUTXO(r)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		if ctx.Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		b, err := cfg.LookupSaved(ctx, cfg.ProjectID, d.TradeIDHint())
		if err != nil || b.ProjectID != cfg.ProjectID {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		credit, err := d.Verify(b)
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if ctx.Err() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		receipt, err := cfg.CommitPaid(ctx, credit)
		if err != nil || ctx.Err() != nil || receipt.Credit != credit || receipt.EffectCount != 1 ||
			(receipt.Kind != PaidV1CommitNew && receipt.Kind != PaidV1CommitExactReplay) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	if !ok {
		return nil, errPaidUTXO
	}
	return handler, nil
}
