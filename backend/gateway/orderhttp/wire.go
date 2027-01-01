package orderhttp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/paymentcontract"
)

var (
	tradePattern   = regexp.MustCompile("^[A-Za-z0-9]{18}$")
	projectPattern = regexp.MustCompile("^prj_[a-f0-9]{32}$")
	usdPattern     = regexp.MustCompile(`^(0|[1-9][0-9]{0,28})(\.[0-9]{1,2})?$`)
)

func privacy(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("X-Content-Type-Options", "nosniff")
}

func validTradeID(id string) bool { return tradePattern.MatchString(id) }

func validReference(ref string) bool {
	return ref != "" && len(ref) <= 128 && strings.TrimSpace(ref) == ref &&
		utf8.ValidString(ref) && !strings.ContainsFunc(ref, unicode.IsControl)
}

func validUSD(amount string) bool {
	return usdPattern.MatchString(amount) && strings.ContainsAny(amount, "123456789")
}

func headerValues(h http.Header, key string) (values []string) {
	for k, v := range h {
		if strings.EqualFold(k, key) {
			values = append(values, v...)
		}
	}
	return values
}

func bearer(headers http.Header) (string, bool) {
	for _, denied := range []string{"Cookie", "X-Project-ID", "X-Principal-ID", "X-Merchant-Project"} {
		if len(headerValues(headers, denied)) != 0 {
			return "", false
		}
	}
	v := headerValues(headers, "Authorization")
	const prefix = "Bearer hxp1_"
	if len(v) != 1 || len(v[0]) != len(prefix)+43 || !strings.HasPrefix(v[0], prefix) {
		return "", false
	}
	s := strings.TrimPrefix(v[0], prefix)
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(s)
	return strings.TrimPrefix(v[0], "Bearer "), err == nil && len(decoded) == 32
}

func orderQuery(r *http.Request) (string, bool) {
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		return "", false
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	ids := q["external_order_id"]
	if err != nil || len(q) != 1 || len(ids) != 1 || !validReference(ids[0]) {
		return "", false
	}
	return ids[0], true
}

// The wire accepts a single UTF-8 object of distinct string fields. Separate
// decoding of each raw string prevents JSON null or lone surrogates becoming
// stable order IDs after the decoder's lossy replacement.
func stringFields(c *gin.Context, limit int64, fields ...string) (map[string]string, bool) {
	return stringFieldsOptional(c, limit, fields, nil)
}

func stringFieldsOptional(c *gin.Context, limit int64, fields, optional []string) (map[string]string, bool) {
	r := c.Request
	formats := headerValues(r.Header, "Content-Type")
	if r.Body == nil || r.ContentLength > limit || len(formats) != 1 {
		return nil, false
	}
	media, attrs, err := mime.ParseMediaType(formats[0])
	if err != nil || media != "application/json" || len(attrs) > 1 || (len(attrs) == 1 && !strings.EqualFold(attrs["charset"], "utf-8")) {
		return nil, false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, r.Body, limit))
	if err != nil || !utf8.Valid(raw) {
		return nil, false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := decoder.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	m := make(map[string]string, len(fields))
	for decoder.More() {
		token, err := decoder.Token()
		key, isString := token.(string)
		if err != nil || !isString {
			return nil, false
		}
		allowed := false
		for _, field := range append(append([]string{}, fields...), optional...) {
			if key == field {
				allowed = true
				break
			}
		}
		if _, exists := m[key]; !allowed || exists {
			return nil, false
		}
		var value *string
		if decoder.Decode(&value) != nil || value == nil || strings.ContainsRune(*value, utf8.RuneError) {
			return nil, false
		}
		m[key] = *value
	}
	if tok, err := decoder.Token(); err != nil || tok != json.Delim('}') {
		return nil, false
	}
	for _, field := range fields {
		if _, ok := m[field]; !ok {
			return nil, false
		}
	}
	_, err = decoder.Token()
	return m, errors.Is(err, io.EOF)
}

func orderStatus(s string) int {
	switch s {
	case "waiting":
		return paymentcontract.OrderStatusWaiting
	case "paid":
		return paymentcontract.OrderStatusSuccess
	case "expired":
		return paymentcontract.OrderStatusExpired
	case "cancelled":
		return paymentcontract.OrderStatusCanceled
	default:
		return 0
	}
}

func successStatus(created bool) int {
	if created {
		return http.StatusCreated
	}
	return http.StatusOK
}

func merchantOrder(c *gin.Context, status int, order orderstore.Order) {
	data := gin.H{
		"external_order_id": order.ExternalOrderID, "trade_id": order.TradeID, "trade_type": "usdt.bep20",
		"mode": "fixed", "chain_id": order.ChainID, "token_contract": order.TokenContract,
		"fiat": "USD", "crypto": "USDT", "money": order.PriceUSD, "rate": order.RateUSDPerUSDT, "rate_unit": "USD/USDT",
		"address": order.Recipient, "amount": order.PayableUSDT, "expired_at": order.ExpiresAt.Unix(),
		"status": orderStatus(order.Status), "payment_url": order.PaymentURL, "reselect": false,
	}
	if order.TON != nil {
		data = tonOrderWire(order)
	}
	if c.Request.Method == http.MethodPost {
		data["received_amount"] = nil
	}
	c.JSON(status, gin.H{"code": status, "msg": "success", "data": data})
}

func merchantError(c *gin.Context, status int, code string) {
	c.JSON(status, gin.H{"code": status, "msg": "request rejected", "error": gin.H{"code": code, "params": gin.H{}}})
}

func createError(err error) (int, string) {
	switch {
	case errors.Is(err, owner.ErrUnauthorized):
		return http.StatusUnauthorized, "credential_authentication_failed"
	case errors.Is(err, orderstore.ErrInvalid):
		return http.StatusBadRequest, "invalid_request"
	case errors.Is(err, orderstore.ErrIntentConflict):
		return http.StatusConflict, "intent_conflict"
	case errors.Is(err, orderstore.ErrAmountCapacity):
		return http.StatusConflict, "amount_capacity_exhausted"
	case errors.Is(err, orderstore.ErrPaymentNotReady):
		return http.StatusServiceUnavailable, "payment_not_ready"
	default:
		return http.StatusServiceUnavailable, "order_create_unavailable"
	}
}
