package merchant

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

const (
	manualTestOrigin = "https://checkout.invalid"
	manualTestRef    = "sku /+ 24"
	manualTestTrade  = "HUETIXTESTORDER001"
	manualTestTx     = "0xabababababababababababababababababababababababababababababababab"
	manualTestEvent  = "40f16e798cba00f70cd05d0f9f4026af0a844db1191a967a2194deceb4a8f081"
	manualTestRID    = "0123456789abcdef0123456789abcdef"
)

func manualTestTerms() map[string]any {
	return map[string]any{
		"schema": "huetix-bsc-usdt-checkout-v3", "external_order_id": manualTestRef, "trade_id": manualTestTrade,
		"trade_type": "usdt.bep20", "fiat": "JPY", "money": "320", "minor": "320", "scale": 0,
		"chain_id": 56, "token_contract": "0x55d398326f99059ff775485246999027b3197955",
		"asset": "USDT", "asset_decimals": 18, "recipient": "0x2222222222222222222222222222222222222222",
		"rate": "149.12", "rate_unit": "JPY/USDT", "actual_amount": "0.11", "actual_amount_raw": "110000000000000000",
		"status": "waiting", "payment_url": manualTestOrigin + "/pay/checkout/" + manualTestTrade,
		"created_at_utc": "2026-12-10T03:00:00Z", "expired_at_utc": "2026-12-10T03:20:00Z",
		"callback_profile": "huetix-paid-v3",
	}
}

type manualTestRoundTrip func(*http.Request) (*http.Response, error)

func (f manualTestRoundTrip) RoundTrip(q *http.Request) (*http.Response, error) { return f(q) }

func manualTestReply(code int, data map[string]any, errCode string) *http.Response {
	packet := map[string]any{"code": code}
	if data != nil {
		packet["data"] = data
	}
	if errCode != "" {
		packet["error"] = map[string]any{"code": errCode}
	}
	raw, _ := json.Marshal(packet)
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {manualTestRID}},
		ContentLength: int64(len(raw)), Body: io.NopCloser(strings.NewReader(string(raw)))}
}

func TestManualFiatCreateReplayReadAndNoFallback(t *testing.T) {
	ctx := context.Background()
	token := fixtureBearer(31)
	c, err := NewManualFiatClient(manualTestOrigin, token)
	if err != nil {
		t.Fatal(err)
	}
	call := 0
	c.wire.http.Transport = manualTestRoundTrip(func(q *http.Request) (*http.Response, error) {
		call++
		if q.Host != "checkout.invalid" || q.URL.Path != "/api/merchant/v2/order" || q.GetBody != nil ||
			q.Header.Get("Authorization") != "Bearer "+token {
			t.Fatal("wrong checkout origin, profile, or request")
		}
		data := manualTestTerms()
		switch call {
		case 1, 2:
			if q.Method != http.MethodPost || q.URL.RawQuery != "" {
				t.Fatal("wrong create route")
			}
			defer q.Body.Close()
			got := map[string]any{}
			if err := json.NewDecoder(q.Body).Decode(&got); err != nil ||
				!reflect.DeepEqual(got, map[string]any{"external_order_id": manualTestRef, "fiat": "JPY", "money": "320", "trade_type": "usdt.bep20"}) {
				t.Fatal("wrong exact create intent")
			}
			if call == 1 {
				return manualTestReply(201, data, ""), nil
			}
			data["status"] = "paid"
			return manualTestReply(200, data, ""), nil
		case 3, 4, 5:
			if q.Method != http.MethodGet || q.URL.Query().Get("external_order_id") != manualTestRef || len(q.URL.Query()) != 1 {
				t.Fatal("wrong read route")
			}
			if call == 3 {
				data["status"] = "paid"
				return manualTestReply(200, data, ""), nil
			}
			if call == 4 {
				return manualTestReply(404, nil, "order_not_found"), nil
			}
			// A well-formed legacy-shaped result at the v2 endpoint must not cause a v1 retry.
			return manualTestReply(200, map[string]any{"trade_id": manualTestTrade, "money": "3.20", "fiat": "USD", "status": 2, "mode": "fixed"}, ""), nil
		case 6:
			data["payment_url"] = "https://untrusted.invalid/pay/checkout/" + manualTestTrade
			return manualTestReply(201, data, ""), nil
		default:
			t.Fatal("unexpected request or retry")
			return nil, errors.New("unexpected request")
		}
	})

	in := ManualFiatCreateInput{ExternalOrderID: manualTestRef, Fiat: "JPY", Money: "320"}
	first, err := c.CreateOrder(ctx, in)
	if err != nil || first.Created == nil || !*first.Created || first.Status != ManualFiatWaiting ||
		first.Original != (ExactFiatAmount{Currency: "JPY", Decimal: "320", MinorUnits: "320", Scale: 0}) ||
		first.Amount != (ExactAssetAmount{Asset: "USDT", Decimal: "0.11", Raw: "110000000000000000", Decimals: 18}) {
		t.Fatalf("invalid first verified order: %#v %v", first, err)
	}
	replay, err := c.CreateOrder(ctx, in)
	if err != nil || replay.Created == nil || *replay.Created || replay.TradeID != first.TradeID ||
		replay.Amount != first.Amount || replay.Status != ManualFiatPaid {
		t.Fatalf("invalid exact replay: %#v %v", replay, err)
	}
	read, err := c.GetOrder(ctx, manualTestRef)
	if err != nil || read.Created != nil || read.TradeID != first.TradeID || read.Original != first.Original || read.Status != ManualFiatPaid {
		t.Fatalf("invalid saved order: %#v %v", read, err)
	}
	check := func(err error, kind ErrorKind, code string, unknown bool) {
		t.Helper()
		var safe *Error
		if !errors.As(err, &safe) || safe.Kind != kind || safe.Code != code || safe.RequestID != manualTestRID || safe.OutcomeUnknown != unknown {
			t.Fatalf("invalid error boundary: %#v", err)
		}
	}
	_, err = c.GetOrder(ctx, manualTestRef)
	check(err, APIError, "order_not_found", false)
	_, err = c.GetOrder(ctx, manualTestRef)
	check(err, ProtocolError, "invalid_manual_fiat_order", false)
	_, err = c.CreateOrder(ctx, in)
	check(err, ProtocolError, "invalid_manual_fiat_order", true)
	in.Money = "0.1"
	if _, err := c.CreateOrder(ctx, in); err == nil || call != 6 {
		t.Fatal("invalid zero-decimal invoice contacted the server")
	}
	if strings.Contains(fmt.Sprintf("%#v", *c), token) {
		t.Fatal("configured client leaked bearer")
	}
}

func TestManualFiatTypedMoneyAndCheckoutPin(t *testing.T) {
	cases := map[string]string{
		"USD": "2", "EUR": "2", "CHF": "2", "GBP": "2", "CNY": "2", "RUB": "2", "UAH": "2", "BYN": "2", "KZT": "2",
		"PLN": "2", "CZK": "2", "NOK": "2", "SEK": "2", "DKK": "2", "AUD": "2", "CAD": "2", "NZD": "2", "SGD": "2",
		"HKD": "2", "INR": "2", "TRY": "2", "AED": "2", "SAR": "2", "JPY": "0", "CLP": "0", "VND": "0", "KRW": "0",
		"KWD": "3", "BHD": "3", "OMR": "3",
	}
	formats := ManualFiatCurrencyFormats()
	if len(formats) != len(cases) {
		t.Fatalf("unexpected price format count: %d", len(formats))
	}
	configured := map[string]bool{"JPY": true, "KWD": true, "UAH": true, "BTC": true}
	var offered []ManualFiatCurrencyFormat
	for i, format := range formats {
		if (i > 0 && formats[i-1].Currency >= format.Currency) || cases[format.Currency] != fmt.Sprint(format.Scale) {
			t.Fatalf("unexpected price format: %#v", format)
		}
		if configured[format.Currency] {
			offered = append(offered, format)
		}
	}
	if !reflect.DeepEqual(offered, []ManualFiatCurrencyFormat{
		{Currency: "JPY", Scale: 0}, {Currency: "KWD", Scale: 3}, {Currency: "UAH", Scale: 2},
	}) {
		t.Fatal("the storefront did not respect its configured formats")
	}
	first := formats[0]
	formats[0] = ManualFiatCurrencyFormat{Currency: "BTC", Scale: 9}
	if ManualFiatCurrencyFormats()[0] != first {
		t.Fatal("a caller modified the package currency formats")
	}
	for c, s := range cases {
		amount, ok := manualFiatPrice(c, "1")
		if !ok || fmt.Sprint(amount.Scale) != s || amount.MinorUnits != "1"+strings.Repeat("0", amount.Scale) {
			t.Fatalf("bad catalog entry: %s %#v", c, amount)
		}
	}
	for _, pair := range [][2]string{{"usd", "1"}, {"BTC", "1"}, {"JPY", "1.0"}, {"KWD", "1.0001"}, {"RUB", "01.00"}, {"RUB", "1e2"}, {"USD", "0.00"}, {"UAH", strings.Repeat("9", 30)}} {
		if _, ok := manualFiatPrice(pair[0], pair[1]); ok {
			t.Fatalf("accepted invalid currency/amount: %v", pair)
		}
	}
	if a, ok := manualFiatPrice("KWD", "12.3"); !ok || a.Decimal != "12.300" || a.MinorUnits != "12300" {
		t.Fatal("bad three-decimal normalization")
	}
	// Independent mutations must not demote or reinterpret the typed order.
	for k, v := range map[string]any{
		"scale": "0", "token_contract": "0x3333333333333333333333333333333333333333", "chain_id": 1,
		"minor": "0320", "actual_amount_raw": "110000000000000001", "rate_unit": "USD/USDT",
		"created_at_utc": "2026-12-10T03:00:00.000Z", "expired_at_utc": "2026-12-10T03:20:01Z",
		"recipient": "0x0000000000000000000000000000000000000000", "callback_profile": "huetix-paid-v1",
	} {
		terms := manualTestTerms()
		terms[k] = v
		encoded, _ := json.Marshal(terms)
		if _, ok := decodeManualFiat(strictPacket(encoded), manualTestOrigin, manualTestRef, nil, nil, false); ok {
			t.Fatalf("accepted inconsistent %s", k)
		}
	}
}

func TestManualPaidV3IndependentSignedVector(t *testing.T) {
	rawOrder, _ := json.Marshal(manualTestTerms())
	order, ok := decodeManualFiat(strictPacket(rawOrder), manualTestOrigin, manualTestRef, nil, nil, false)
	if !ok {
		t.Fatal("fixture order not decoded")
	}
	k := []byte("independent-synthetic-signature-test-key")
	binding := ManualPaidV3Binding{ProjectID: "prj_00000000000000000000000000000001", KeyVersion: "7", SigningKey: k, Saved: order}
	payload := "{\"actual_amount\":\"0.11\",\"actual_amount_raw\":\"110000000000000000\",\"asset\":\"USDT\",\"asset_decimals\":18,\"chain_id\":56,\"event_id\":\"40f16e798cba00f70cd05d0f9f4026af0a844db1191a967a2194deceb4a8f081\",\"external_order_id\":\"sku /+ 24\",\"fiat\":\"JPY\",\"key_version\":\"7\",\"original_amount\":\"320\",\"original_minor\":\"320\",\"original_scale\":0,\"project_id\":\"prj_00000000000000000000000000000001\",\"receipt_log_ordinal\":31,\"recipient\":\"0x2222222222222222222222222222222222222222\",\"token_contract\":\"0x55d398326f99059ff775485246999027b3197955\",\"trade_id\":\"HUETIXTESTORDER001\",\"trade_type\":\"usdt.bep20\",\"tx_hash\":\"0xabababababababababababababababababababababababababababababababab\"}"
	envelope := "{\"payload\":\"eyJhY3R1YWxfYW1vdW50IjoiMC4xMSIsImFjdHVhbF9hbW91bnRfcmF3IjoiMTEwMDAwMDAwMDAwMDAwMDAwIiwiYXNzZXQiOiJVU0RUIiwiYXNzZXRfZGVjaW1hbHMiOjE4LCJjaGFpbl9pZCI6NTYsImV2ZW50X2lkIjoiNDBmMTZlNzk4Y2JhMDBmNzBjZDA1ZDBmOWY0MDI2YWYwYTg0NGRiMTE5MWE5NjdhMjE5NGRlY2ViNGE4ZjA4MSIsImV4dGVybmFsX29yZGVyX2lkIjoic2t1IC8rIDI0IiwiZmlhdCI6IkpQWSIsImtleV92ZXJzaW9uIjoiNyIsIm9yaWdpbmFsX2Ftb3VudCI6IjMyMCIsIm9yaWdpbmFsX21pbm9yIjoiMzIwIiwib3JpZ2luYWxfc2NhbGUiOjAsInByb2plY3RfaWQiOiJwcmpfMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDEiLCJyZWNlaXB0X2xvZ19vcmRpbmFsIjozMSwicmVjaXBpZW50IjoiMHgyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyIiwidG9rZW5fY29udHJhY3QiOiIweDU1ZDM5ODMyNmY5OTA1OWZmNzc1NDg1MjQ2OTk5MDI3YjMxOTc5NTUiLCJ0cmFkZV9pZCI6IkhVRVRJWFRFU1RPUkRFUjAwMSIsInRyYWRlX3R5cGUiOiJ1c2R0LmJlcDIwIiwidHhfaGFzaCI6IjB4YWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYiJ9\",\"profile\":\"huetix-paid-v3\",\"signature\":\"f1f2e0e5482c0e3f956f4153f4e56918d060961ed6e0160c90ca1ac71a81d704\"}"
	body := []byte(envelope)
	event, err := VerifyManualPaidV3(body, binding)
	if err != nil || event.EventID != manualTestEvent || event.ReceiptLogOrdinal != 31 || event.TxHash != manualTestTx ||
		event.Original != order.Original || event.ProjectID != binding.ProjectID || event.WireSHA256 != fmt.Sprintf("%x", sha256.Sum256(body)) {
		t.Fatalf("independently signed vector refused: %#v %v", event, err)
	}
	if replay, err := VerifyManualPaidV3(body, binding); err != nil || replay != event {
		t.Fatal("exact callback replay did not produce stable evidence")
	}
	verifyBad := func(body []byte, x ManualPaidV3Binding) {
		t.Helper()
		if _, err := VerifyManualPaidV3(body, x); err == nil || strings.Contains(err.Error(), string(k)) {
			t.Fatal("bad callback accepted or signing material leaked")
		}
	}
	verifyBad([]byte(strings.Replace(envelope, "huetix-paid-v3", "huetix-paid-v1", 1)), binding)
	verifyBad([]byte(strings.Replace(envelope, "f1f2e0e5482c0e3f956f4153f4e56918d060961ed6e0160c90ca1ac71a81d704", strings.Repeat("0", 64), 1)), binding)
	verifyBad([]byte(strings.Replace(envelope, "{", "{\"profile\":\"huetix-paid-v3\",", 1)), binding)
	verifyBad([]byte(strings.Repeat(" ", 16*1024)+envelope), binding)
	changed := binding
	changed.ProjectID = "prj_00000000000000000000000000000002"
	verifyBad(body, changed)
	changed = binding
	changed.Saved.Original.MinorUnits = "321"
	verifyBad(body, changed)
	changed = binding
	changed.SigningKey = []byte("wrong key")
	verifyBad(body, changed)
	verifyBad([]byte("{\"payload\":\"eyJhY3R1YWxfYW1vdW50IjoiMC4xMSIsImFjdHVhbF9hbW91bnRfcmF3IjoiMTEwMDAwMDAwMDAwMDAwMDAwIiwiYXNzZXQiOiJVU0RUIiwiYXNzZXRfZGVjaW1hbHMiOjE4LCJjaGFpbl9pZCI6NTYsImV2ZW50X2lkIjoiNDBmMTZlNzk4Y2JhMDBmNzBjZDA1ZDBmOWY0MDI2YWYwYTg0NGRiMTE5MWE5NjdhMjE5NGRlY2ViNGE4ZjA4MSIsImV4dGVybmFsX29yZGVyX2lkIjoic2t1IC8rIDI0IiwiZmlhdCI6IkpQWSIsImtleV92ZXJzaW9uIjoiNyIsIm9yaWdpbmFsX2Ftb3VudCI6IjMyMCIsIm9yaWdpbmFsX21pbm9yIjoiMzIwIiwib3JpZ2luYWxfc2NhbGUiOjAsInByb2plY3RfaWQiOiJwcmpfMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDEiLCJyZWNlaXB0X2xvZ19vcmRpbmFsIjozMSwicmVjaXBpZW50IjoiMHgyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyIiwidG9rZW5fY29udHJhY3QiOiIweDU1ZDM5ODMyNmY5OTA1OWZmNzc1NDg1MjQ2OTk5MDI3YjMxOTc5NTUiLCJ0cmFkZV9pZCI6IkhVRVRJWFRFU1RPUkRFUjAwMSIsInRyYWRlX3R5cGUiOiJ1c2R0LmJlcDIwIiwidHhfaGFzaCI6IjB4YWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYiJ9\",\"profile\":\"huetix-paid-v3\",\"signature\":\"211b9a2efacd5efdf9e3468480e353ca074cb3b2bcc44c950a3542c47ff68f51\"}"), binding)
	verifyBad([]byte("{\"payload\":\"eyJhY3R1YWxfYW1vdW50IjoiMC4xMSIsImFjdHVhbF9hbW91bnRfcmF3IjoiMTEwMDAwMDAwMDAwMDAwMDAwIiwiYXNzZXQiOiJVU0RUIiwiYXNzZXRfZGVjaW1hbHMiOjE4LCJjaGFpbl9pZCI6NTYsImV2ZW50X2lkIjoiMTExMTExMTExMTExMTExMTExMTExMTExMTExMTExMTExMTExMTExMTExMTExMTExMTExMTExMTExMTExMTExMSIsImV4dGVybmFsX29yZGVyX2lkIjoic2t1IC8rIDI0IiwiZmlhdCI6IkpQWSIsImtleV92ZXJzaW9uIjoiNyIsIm9yaWdpbmFsX2Ftb3VudCI6IjMyMCIsIm9yaWdpbmFsX21pbm9yIjoiMzIwIiwib3JpZ2luYWxfc2NhbGUiOjAsInByb2plY3RfaWQiOiJwcmpfMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDEiLCJyZWNlaXB0X2xvZ19vcmRpbmFsIjozMSwicmVjaXBpZW50IjoiMHgyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyIiwidG9rZW5fY29udHJhY3QiOiIweDU1ZDM5ODMyNmY5OTA1OWZmNzc1NDg1MjQ2OTk5MDI3YjMxOTc5NTUiLCJ0cmFkZV9pZCI6IkhVRVRJWFRFU1RPUkRFUjAwMSIsInRyYWRlX3R5cGUiOiJ1c2R0LmJlcDIwIiwidHhfaGFzaCI6IjB4YWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYiJ9\",\"profile\":\"huetix-paid-v3\",\"signature\":\"95a868fda72ea6daa13eb9403671a0dbe6ebaa7445fa49e8003aa1c7e2108209\"}"), binding)
	verifyBad([]byte("{\"payload\":\"eyJhY3R1YWxfYW1vdW50IjoiMC4xMSIsImFjdHVhbF9hbW91bnRfcmF3IjoiMTEwMDAwMDAwMDAwMDAwMDAwIiwiYXNzZXQiOiJVU0RUIiwiYXNzZXRfZGVjaW1hbHMiOjE4LCJjaGFpbl9pZCI6NTYsImV2ZW50X2lkIjoiNDBmMTZlNzk4Y2JhMDBmNzBjZDA1ZDBmOWY0MDI2YWYwYTg0NGRiMTE5MWE5NjdhMjE5NGRlY2ViNGE4ZjA4MSIsImV4dGVybmFsX29yZGVyX2lkIjoic2t1IC8rIDI0IiwiZmlhdCI6IkpQWSIsImtleV92ZXJzaW9uIjoiNyIsIm9yaWdpbmFsX2Ftb3VudCI6IjMyMCIsIm9yaWdpbmFsX21pbm9yIjoiMzIwIiwib3JpZ2luYWxfc2NhbGUiOjEsInByb2plY3RfaWQiOiJwcmpfMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDEiLCJyZWNlaXB0X2xvZ19vcmRpbmFsIjozMSwicmVjaXBpZW50IjoiMHgyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyIiwidG9rZW5fY29udHJhY3QiOiIweDU1ZDM5ODMyNmY5OTA1OWZmNzc1NDg1MjQ2OTk5MDI3YjMxOTc5NTUiLCJ0cmFkZV9pZCI6IkhVRVRJWFRFU1RPUkRFUjAwMSIsInRyYWRlX3R5cGUiOiJ1c2R0LmJlcDIwIiwidHhfaGFzaCI6IjB4YWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYmFiYWJhYiJ9\",\"profile\":\"huetix-paid-v3\",\"signature\":\"2cc3a5a410254fd599db16884737bba4fa0dae7af1a717af2c1f381fa217b4a9\"}"), binding)
	if !strings.Contains(payload, "\"original_scale\":0") || strings.Contains(fmt.Sprintf("%#v", binding), string(k)) {
		t.Fatal("fixture or key redaction changed")
	}
}

func TestLegacyRUBUsesExplicitProfile(t *testing.T) {
	c, err := NewManualFiatClient(manualTestOrigin, fixtureBearer(31))
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	c.wire.http.Transport = manualTestRoundTrip(func(q *http.Request) (*http.Response, error) {
		calls++
		if q.URL.Path != manualFiatPath {
			t.Fatal("unexpected route")
		}
		data := manualTestTerms()
		data["schema"], data["callback_profile"] = legacyRUBSchema, LegacyRUBPaidV2Profile
		data["fiat"], data["money"], data["minor"], data["scale"], data["rate_unit"] = "RUB", "600.10", "60010", 2, "RUB/USDT"
		if q.Method == http.MethodPost {
			defer q.Body.Close()
			var input manualFiatPost
			if err := json.NewDecoder(q.Body).Decode(&input); err != nil || input.Fiat != "RUB" || input.Money != "600.10" {
				t.Fatalf("invalid legacy RUB request: %#v %v", input, err)
			}
			return manualTestReply(201, data, ""), nil
		}
		return manualTestReply(200, data, ""), nil
	})
	ctx := context.Background()
	first, err := c.CreateLegacyRUBOrder(ctx, manualTestRef, "600.10")
	if err != nil || first.CallbackProfile != LegacyRUBPaidV2Profile || first.Original.MinorUnits != "60010" {
		t.Fatalf("invalid legacy create: %#v %v", first, err)
	}
	read, err := c.GetLegacyRUBOrder(ctx, manualTestRef)
	if err != nil || read.Created != nil || read.CallbackProfile != LegacyRUBPaidV2Profile {
		t.Fatalf("invalid legacy read: %#v %v", read, err)
	}
	_, err = c.GetOrder(ctx, manualTestRef)
	var protocol *Error
	if !errors.As(err, &protocol) || protocol.Code != "invalid_manual_fiat_order" || calls != 3 {
		t.Fatalf("common path should reject legacy with no fallback: %v, %d calls", err, calls)
	}
}
