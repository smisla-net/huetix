package merchant

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxSafeInteger    = int64(9_007_199_254_740_991)
	tonContract       = "ton-memo-v1"
	tonUSDTMaster     = "EQCxE6mUtQJKFnGfaROTKOt1lZbDiiX1kCixRv7Nw2Id_sDs"
	tonMaxRaw         = "1329227995784915872903807060280344575"
	tonAmountPolicy   = "ton-invoice-exact-v1"
	tonMatchingPolicy = "ton-invoice-memo-v1"
)

var (
	wireTradeID      = regexp.MustCompile("^[A-Za-z0-9]{18}$")
	wireMoney        = regexp.MustCompile("^(0|[1-9][0-9]*)([.][0-9]+)?$")
	wireRaw          = regexp.MustCompile("^(0|[1-9][0-9]*)$")
	tonMemoShape     = regexp.MustCompile("^[1-9][0-9]{7}$")
	tonFriendlyShape = regexp.MustCompile("^[A-Za-z0-9_-]{48}$")
	errWire          = errors.New("invalid Merchant API response")
)

// Go's decoder substitutes U+FFFD for an escaped unmatched surrogate. Reject
// those escapes before decoding, so an invalid identifier cannot compare as
// the shop's legitimate literal U+FFFD. Escaped surrogate pairs are allowed.
func validScalars(raw []byte) bool {
	quoted := false
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '"':
			quoted = !quoted
		case '\\':
			if !quoted {
				return false
			}
			i++
			if i >= len(raw) {
				return false
			}
			if raw[i] != 'u' {
				continue
			}
			part, ok := hexWord(raw[i+1:])
			if !ok {
				return false
			}
			i += 4
			if part >= 0xD800 && part <= 0xDBFF {
				if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
					return false
				}
				low, ok := hexWord(raw[i+3:])
				if !ok || low < 0xDC00 || low > 0xDFFF {
					return false
				}
				i += 6
			} else if part >= 0xDC00 && part <= 0xDFFF {
				return false
			}
		}
	}
	return !quoted
}

func hexWord(raw []byte) (uint64, bool) {
	if len(raw) < 4 {
		return 0, false
	}
	for _, c := range raw[:4] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(string(raw[:4]), 16, 16)
	return n, err == nil
}

func strictPacket(raw []byte) map[string]any {
	if !utf8.Valid(raw) || !validScalars(raw) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	value, err := readWire(dec, 0)
	if err != nil {
		return nil
	}
	root, ok := value.(map[string]any)
	if _, err := dec.Token(); !ok || err != io.EOF {
		return nil
	}
	return root
}

func readWire(dec *json.Decoder, depth int) (any, error) {
	if depth > 24 {
		return nil, errWire
	}
	token, err := dec.Token()
	if err != nil {
		return nil, errWire
	}
	switch token {
	case json.Delim('{'):
		obj := make(map[string]any)
		for dec.More() {
			raw, err := dec.Token()
			name, ok := raw.(string)
			if err != nil || !ok {
				return nil, errWire
			}
			if _, exists := obj[name]; exists {
				return nil, errWire
			}
			value, err := readWire(dec, depth+1)
			if err != nil {
				return nil, errWire
			}
			obj[name] = value
		}
		if end, err := dec.Token(); err != nil || end != json.Delim('}') {
			return nil, errWire
		}
		return obj, nil
	case json.Delim('['):
		arr := make([]any, 0)
		for dec.More() {
			value, err := readWire(dec, depth+1)
			if err != nil {
				return nil, errWire
			}
			arr = append(arr, value)
		}
		if end, err := dec.Token(); err != nil || end != json.Delim(']') {
			return nil, errWire
		}
		return arr, nil
	case json.Delim(']'), json.Delim('}'):
		return nil, errWire
	default:
		return token, nil
	}
}

func wireInt(raw any) (int64, bool) {
	n, ok := raw.(json.Number)
	if !ok || !wireRaw.MatchString(n.String()) {
		return 0, false
	}
	v, err := n.Int64()
	return v, err == nil && v >= 1 && v <= maxSafeInteger
}

// canonicalTONRecipient binds the nonbounceable mainnet basechain buyer
// address to the same stored raw 256-bit account, with its CRC16/XMODEM.
func canonicalTONRecipient(friendly string, raw any) bool {
	if !tonFriendlyShape.MatchString(friendly) {
		return false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(friendly)
	if err != nil || len(b) != 36 || b[0] != 0x51 || b[1] != 0 ||
		base64.RawURLEncoding.EncodeToString(b) != friendly {
		return false
	}
	var crc uint16
	for _, x := range b[:34] {
		crc ^= uint16(x) << 8
		for bit := 0; bit < 8; bit++ {
			if crc&0x8000 != 0 {
				crc = (crc << 1) ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc == binary.BigEndian.Uint16(b[34:]) && raw == "0:"+hex.EncodeToString(b[2:34])
}

// Known TON v1 orders must project a complete, coherent saved memo payment
// on both POST and GET. No extra hard-coded fields apply to future rails.
func validTONOrder(data map[string]any, o Order, requestedContract string) bool {
	if o.TradeType != "ton.gram" && o.TradeType != "usdt.ton" {
		return true
	}
	crypto, decimals, jetton := "GRAM", 9, ""
	if o.TradeType == "usdt.ton" {
		crypto, decimals, jetton = "USDT", 6, "jetton="+tonUSDTMaster+"&"
	}
	chain, hasChain := data["chain_id"]
	master, hasMaster := data["token_contract"]
	global, hasGlobal := data["network_global_id"].(json.Number)
	if (o.Created != nil && requestedContract != tonContract) ||
		o.PaymentContract == nil || *o.PaymentContract != tonContract || o.Network == nil || *o.Network != "ton-mainnet" ||
		!hasGlobal || global.String() != "-239" || !hasChain || chain != nil || !hasMaster ||
		data["amount_policy"] != tonAmountPolicy || data["matching_policy"] != tonMatchingPolicy ||
		(crypto == "USDT" && master != tonUSDTMaster) || (crypto == "GRAM" && master != nil) ||
		o.Decimals == nil || *o.Decimals != int64(decimals) || o.Crypto != crypto || o.RateUnit != "USD/"+crypto ||
		o.MemoRequired == nil || !*o.MemoRequired || o.Memo == nil || !tonMemoShape.MatchString(*o.Memo) ||
		!canonicalTONRecipient(o.Address, data["address_raw"]) || o.AmountRaw == nil || !positiveMoney(wireRaw, *o.AmountRaw) {
		return false
	}
	raw := *o.AmountRaw
	if len(raw) > len(tonMaxRaw) || (len(raw) == len(tonMaxRaw) && raw > tonMaxRaw) {
		return false
	}
	whole, fraction, _ := strings.Cut(o.Amount, ".")
	if len(fraction) > decimals || strings.TrimLeft(whole+fraction+strings.Repeat("0", decimals-len(fraction)), "0") != raw {
		return false
	}
	return o.PaymentURI != nil && *o.PaymentURI == "ton://transfer/"+o.Address+"?"+jetton+"amount="+raw+"&text="+*o.Memo
}

func decodeOrder(raw any, origin, ref, rail, money string, created *bool, requestedContract string) (Order, bool) {
	data, good := raw.(map[string]any)
	if !good {
		return Order{}, false
	}
	text := func(key string) string {
		value, ok := data[key].(string)
		good = good && ok && nonemptyText(value)
		return value
	}
	optionalText := func(key string) *string {
		if data[key] == nil {
			return nil
		}
		v := text(key)
		return &v
	}
	number := func(key string) int64 {
		v, ok := wireInt(data[key])
		good = good && ok
		return v
	}
	optionalNumber := func(key string) *int64 {
		if data[key] == nil {
			return nil
		}
		v := number(key)
		return &v
	}

	var memoRequired *bool
	if data["memo_required"] != nil {
		value, ok := data["memo_required"].(bool)
		good = good && ok
		memoRequired = &value
	}
	o := Order{
		ExternalOrderID: text("external_order_id"), TradeID: text("trade_id"), TradeType: text("trade_type"),
		Money: text("money"), Amount: text("amount"), Rate: text("rate"), RateUnit: text("rate_unit"),
		Fiat: text("fiat"), Crypto: text("crypto"), Address: text("address"), ExpiredAt: number("expired_at"),
		PaymentURL: text("payment_url"), Created: created, ChainID: optionalNumber("chain_id"),
		TokenContract: optionalText("token_contract"), Network: optionalText("network"), Decimals: optionalNumber("decimals"),
		AmountRaw: optionalText("amount_raw"), PaymentContract: optionalText("payment_contract"),
		MemoRequired: memoRequired, Memo: optionalText("memo"), PaymentURI: optionalText("payment_uri"),
	}
	status := number("status")
	mode := text("mode")
	if !good || o.ExternalOrderID != ref || !wireTradeID.MatchString(o.TradeID) ||
		o.PaymentURL != origin+"/pay/checkout/"+o.TradeID || o.Fiat != "USD" || mode != "fixed" ||
		!positiveMoney(usdPattern, o.Money) || !positiveMoney(wireMoney, o.Amount) ||
		!positiveMoney(wireMoney, o.Rate) || status < int64(Waiting) || status > int64(Cancelled) ||
		(rail != "" && o.TradeType != rail) || (money != "" && decimalKey(o.Money) != decimalKey(money)) ||
		(o.AmountRaw != nil && !wireRaw.MatchString(*o.AmountRaw)) ||
		(o.MemoRequired != nil && *o.MemoRequired && o.Memo == nil) {
		return Order{}, false
	}
	o.Status = OrderStatus(status)
	if !validTONOrder(data, o, requestedContract) || !validUTXOOrder(data, o, requestedContract) {
		return Order{}, false
	}
	return o, true
}

func recognizedError(status int, raw any) string {
	const unknown = "unexpected_http_error"
	obj, ok := raw.(map[string]any)
	if !ok {
		return unknown
	}
	code, _ := obj["code"].(string)
	switch status {
	case 400:
		if code == "invalid_request" || code == "memo_contract_required" || code == "payment_contract_required" {
			return code
		}
	case 401:
		if code == "credential_authentication_failed" {
			return code
		}
	case 404:
		if code == "order_not_found" {
			return code
		}
	case 409:
		if code == "intent_conflict" || code == "amount_capacity_exhausted" {
			return code
		}
	case 503:
		if code == "payment_not_ready" || code == "order_create_unavailable" || code == "order_read_unavailable" {
			return code
		}
	}
	return unknown
}
