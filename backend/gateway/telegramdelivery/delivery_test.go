package telegramdelivery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

var refO = "HX-" + strings.Repeat("1", 32)
var refE = "EV-" + strings.Repeat("b", 32)

func fixture() (Job, Route, Token) {
	id := Identity{ProjectID: "A", DestinationID: "sales", Kind: "payment.confirmed", Revision: 4}
	j := Job{Identity: id, Event: Event{OrderRef: refO, EventRef: refE, Method: "usdc.bep20", AmountRaw: "100000000000000001", OccurredAt: time.Unix(1700000000, 0)}, Lease: "nonce", Attempt: 1}
	r := Route{Identity: id, ChatID: -100123456, ThreadID: 2, BotID: 87, CredentialGeneration: 2, BotMode: "global", Locale: "ru"}
	token, _ := NewToken("87:" + strings.Repeat("x", 30))
	return j, r, token
}

type round func(*http.Request) (*http.Response, error)

func (r round) RoundTrip(req *http.Request) (*http.Response, error) { return r(req) }
func fake(respond round) *Transport {
	t := NewTransport()
	t.client.Transport = respond
	return t
}
func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}
func TestRenderAllowlistAndExactUnits(t *testing.T) {
	j, r, _ := fixture()
	for key, want := range map[string]string{"usdc.bep20": "0.100000000000000001 USDC\nСеть: BNB Smart Chain", "usdc.erc20": "100000000000.000001 USDC\nСеть: Ethereum", "ton.gram": "100000000.000000001 GRAM\nСеть: TON", "tron.trx": "100000000000.000001 TRX\nСеть: TRON"} {
		j.Method = key
		got, ok := render(j.Event, r)
		if !ok || !strings.Contains(got, want) || !strings.Contains(got, refE) || !strings.Contains(got, "UTC") {
			t.Fatalf("%s: %s", key, got)
		}
	}
	for _, loc := range []string{"ru", "en", "zh-CN"} {
		r.Locale = loc
		j.AmountRaw = "1"
		for k := range assets {
			j.Method = k
			if _, ok := render(j.Event, r); !ok {
				t.Fatal(k, loc)
			}
		}
	}
	j.Method = "rogue"
	if _, ok := render(j.Event, r); ok {
		t.Fatal("unknown asset")
	}
	j.Method = "usdt.bep20"
	for _, raw := range []string{"1e9", "0", "001", "1.2", strings.Repeat("1", 79)} {
		j.AmountRaw = raw
		if _, ok := render(j.Event, r); ok {
			t.Fatal(raw)
		}
	}
	j.AmountRaw = "1"
	j.OrderRef = "password@example.org"
	if _, ok := render(j.Event, r); ok {
		t.Fatal("private ref")
	}
}
func TestRenderLocalizedProjectNotices(t *testing.T) {
	j, r, _ := fixture()
	j.OccurredAt = time.Date(2026, 12, 13, 20, 17, 5, 123456000, time.FixedZone("fixture", 3*60*60))
	for _, tc := range []struct {
		locale, kind, text string
	}{
		{"en", "invoice.created", "🧾 Invoice created\n\nAmount due: 0.100000000000000001 USDC\nNetwork: BNB Smart Chain\nOrder: " + refO + "\nTime: 2026-12-13 17:17:05.123456 UTC\nEvent: " + refE},
		{"ru", "payment.confirmed", "✅ Оплата подтверждена\n\nПодтверждённая сумма: 0.100000000000000001 USDC\nСеть: BNB Smart Chain\nЗаказ: " + refO + "\nВремя: 2026-12-13 17:17:05.123456 UTC\nСобытие: " + refE},
		{"zh-CN", "payment.confirmed", "✅ 付款已确认\n\n已确认金额：0.100000000000000001 USDC\n网络：BNB Smart Chain\n订单：" + refO + "\n时间：2026-12-13 17:17:05.123456 UTC\n事件：" + refE},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			r.Locale, r.Kind = tc.locale, tc.kind
			if got, ok := render(j.Event, r); !ok || got != tc.text {
				t.Fatalf("unexpected localized message %q", got)
			}
		})
	}
	r.Locale, r.Kind = "en", "observer_blind"
	if _, ok := render(j.Event, r); ok {
		t.Fatal("operator alarm entered the project template")
	}
}

func TestStrictTelegram(t *testing.T) {
	j, r, token := fixture()
	msg, _ := render(j.Event, r)
	b, _ := json.Marshal(msg)
	ack := `{"ok":true,"result":{"message_id":4,"text":` + string(b) + `,"chat":{"id":-100123456,"type":"supergroup"},"message_thread_id":2}}`
	for _, x := range []struct {
		status            int
		body, state, code string
	}{
		{200, ack, Delivered, "telegram_ack"},
		{200, strings.Replace(ack, "supergroup", "private", 1), Unknown, "ack_mismatch"},
		{200, strings.Replace(ack, "EV-", "wrong-", 1), Unknown, "ack_mismatch"},
		{200, strings.Replace(ack, `"message_id":4`, `"message_id":3,"message_id":4`, 1), Unknown, "ack_unknown"},
		{200, strings.Replace(ack, `"message_id":4`, `"Message_id":3,"message_id":4`, 1), Unknown, "ack_unknown"},
		{200, strings.Replace(ack, "message_id", "meſſage_id", 1), Unknown, "ack_unknown"},
		{200, strings.Replace(ack, "-100123456", "-777", 1), Unknown, "ack_mismatch"},
		{200, strings.Replace(ack, "thread_id\":2", "thread_id\":3", 1), Unknown, "ack_mismatch"},
		{200, strings.Replace(ack, "message_id\":4", "message_id\":0", 1), Unknown, "ack_mismatch"},
		{429, "{}", Unknown, "rate_limit_unknown"}, {200, "{}", Unknown, "ack_unknown"}, {200, ack + "{}", Unknown, "ack_unknown"},
		{200, strings.Repeat(" ", 33000) + ack, Unknown, "ack_unknown"},
		{429, `{"ok":false,"error_code":429,"parameters":{"retry_after":21}}`, Retry, "rate_limited"},
		{429, `{"ok":false,"error_code":429,"parameters":{"retry_after":100000}}`, Failed, "rate_limit_unusable"},
		{403, `{"ok":false,"error_code":403,"description":"private secret"}`, Failed, "telegram_rejected"},
		{400, `{"ok":false,"error_code":400,"parameters":{"migrate_to_chat_id":-1}}`, Failed, "destination_changed"},
		{502, `{"ok":false,"error_code":502}`, Unknown, "ack_unknown"},
	} {
		calls := 0
		tr := fake(func(req *http.Request) (*http.Response, error) {
			calls++
			if req.Method != "POST" || req.URL.Host != "api.telegram.org" || req.URL.Scheme != "https" || req.URL.RawQuery != "" || req.URL.Path != "/bot"+token.raw+"/sendMessage" || req.GetBody != nil {
				t.Fatal("request")
			}
			raw, _ := io.ReadAll(req.Body)
			var body map[string]any
			d := json.NewDecoder(bytes.NewReader(raw))
			d.UseNumber()
			_ = d.Decode(&body)
			if len(body) != 3 || body["text"] != msg || body["chat_id"].(json.Number).String() != "-100123456" || body["message_thread_id"].(json.Number).String() != "2" {
				t.Fatal("routing")
			}
			return response(x.status, x.body), nil
		})
		got := tr.send(context.Background(), r, token, msg)
		if got.State != x.state || got.Code != x.code || calls != 1 {
			t.Fatalf("%d %s: %+v", x.status, x.code, got)
		}
		if got.State == Retry && got.RetryAfter != 21*time.Second || got.State == Delivered && got.MessageID != 4 {
			t.Fatal(got)
		}
	}
	if s := fmt.Sprintf("%+v %#v %s", token, token, token); strings.Contains(s, token.raw) || !strings.Contains(s, "REDACTED") {
		t.Fatal("format leak")
	}
	for _, unsafe := range []string{"87:x", "0087:" + strings.Repeat("x", 30), "87:" + strings.Repeat("x", 25) + "/host", " https://localhost"} {
		if _, err := NewToken(unsafe); err == nil {
			t.Fatal("bad token allowed")
		}
	}
}
func TestNoRedirectNoImplicitTopicAndChallengeOnly(t *testing.T) {
	_, r, tok := fixture()
	r.ThreadID = 0
	calls := 0
	tr := fake(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Host != "api.telegram.org" {
			t.Fatal("redirect")
		}
		b, _ := io.ReadAll(req.Body)
		var body map[string]any
		if json.Unmarshal(b, &body) != nil || len(body) != 2 {
			t.Fatal("verification must use plain text and the exact chat, without a topic")
		}
		text, ok := body["text"].(string)
		if !ok || !strings.HasPrefix(text, "🔎 Huetix · Проверка получателя в Telegram\n\n") ||
			!strings.HasSuffix(text, "\n\n"+strings.Repeat("1", 32)) {
			t.Fatal("verification instructions or code missing")
		}
		h := response(307, "")
		h.Header.Set("Location", "https://elsewhere.invalid")
		return h, nil
	})
	out := tr.test(context.Background(), r, tok, strings.Repeat("1", 32))
	if calls != 1 || out.State != Unknown {
		t.Fatal(out)
	}
	out = tr.test(context.Background(), r, tok, "untrusted free text")
	if calls != 1 || out.State != Failed {
		t.Fatal(out)
	}
	tr = fake(func(req *http.Request) (*http.Response, error) {
		return response(200, `{"ok":true,"result":{"chat":{"id":-100123456},"message_id":99,"message_thread_id":7}}`), nil
	})
	if out = tr.test(context.Background(), r, tok, strings.Repeat("1", 32)); out.State != Unknown {
		t.Fatal(out)
	}
}

type memory struct {
	job      Job
	begin    bool
	called   bool
	outcome  Outcome
	finished int
}

func (m *memory) Claim(context.Context) (Job, bool, error) { return m.job, true, nil }
func (m *memory) BeginSend(context.Context, Job, int64) (bool, error) {
	m.called = true
	return m.begin, nil
}
func (m *memory) Finish(_ context.Context, _ Job, o Outcome) error {
	m.outcome = o
	m.finished++
	return nil
}
func TestWorkerFenceAndNoScopeFallback(t *testing.T) {
	j, r, tok := fixture()
	m := &memory{job: j, begin: true}
	calls := 0
	tr := fake(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("secret URL, must not escape")
	})
	w := Worker{Store: m, Resolve: func(context.Context, Identity) (Route, Token, error) { return r, tok, nil }, Transport: tr}
	check := func(n int, state string) {
		t.Helper()
		m.outcome = Outcome{}
		ok, err := w.Once(context.Background())
		if !ok || err != nil || calls != n || m.outcome.State != state {
			t.Fatal(ok, err, calls, m.outcome)
		}
	}
	check(1, Unknown)
	m.begin = false
	check(1, "")
	m.begin = true
	r.ProjectID = "B"
	check(1, Failed)
	r.ProjectID = "A"
	r.BotID = 55
	check(1, Failed)
	r.BotID = 87
	w.Resolve = func(context.Context, Identity) (Route, Token, error) { return Route{}, Token{}, ErrRevoked }
	check(1, Revoked)
	w.Resolve = func(context.Context, Identity) (Route, Token, error) {
		return Route{}, Token{}, errors.New("sensitive")
	}
	check(1, Retry)
	m.job.Attempt = MaxAttempts
	check(1, Failed)
	if m.outcome.Code != "budget_exhausted" {
		t.Fatal(m.outcome)
	}
}
