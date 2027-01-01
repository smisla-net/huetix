package dialog

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestTelegramLanguageNormalizationAndFallback(t *testing.T) {
	handle := "d_viHfk-bq_4DcG_-DDOe1Fg"
	for _, tc := range []struct {
		tag   string
		hint  language
		reply string
	}{
		{"ru-RU", russian, "Открыть поиск"},
		{"en-GB", english, "Open search"},
		{"zh-Hans-CN", chinese, "打开搜索"},
		{"zh-TW", chinese, "打开搜索"},
		{"es-MX", "", "Open search"},
		{"ru--RU", "", "Open search"},
		{"", "", "Open search"},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			inline := fmt.Sprintf(`{"update_id":3,"inline_query":{"id":"query1","from":{"id":23,"is_bot":false,"language_code":%q,"first_name":"unused-profile"},"query":"private term","offset":"","chat_type":"group"}}`, tc.tag)
			for _, raw := range [][]byte{
				fixtureUpdateInLanguage(1, 23, "/language", "", tc.tag),
				fixtureUpdateInLanguage(2, 23, "", handle, tc.tag),
				[]byte(inline),
			} {
				minimal, ok := MinimalUpdate(raw, 4)
				u, parsed := parseUpdate(minimal, 4)
				if !ok || !parsed || u.locale != tc.hint || strings.Contains(string(minimal), "unused-profile") {
					t.Fatalf("normalized locale=%q, want %q", u.locale, tc.hint)
				}
			}
			calls, err := Respond(t.Context(), nil, nil, 4, 10, []byte(inline))
			if err != nil || len(calls) != 1 || calls[0].Method != "answerInlineQuery" ||
				!strings.Contains(string(calls[0].Payload), tc.reply) || strings.Contains(string(calls[0].Payload), "private term") {
				t.Fatal("wrong localized neutral fallback")
			}
		})
	}
	for _, input := range []string{"/language ru", "/language@another_bot"} {
		if ValidUpdate(fixtureUpdate(1, 23, input, ""), 4) {
			t.Fatal("unexpected direct language override")
		}
	}
}

func TestLanguageChoiceAndLegacyPromptRepresentation(t *testing.T) {
	for _, prompt := range []string{"", projectSearch, orderSearch, invoiceAmount} {
		for _, preference := range []language{"", english, russian, chinese} {
			state := packSessionPrompt(prompt, preference)
			got, gotPreference := unpackSessionPrompt(state)
			if got != prompt || gotPreference != preference || (preference == "" && state != prompt) {
				t.Fatalf("wrong prompt or preference round trip for %q/%q", prompt, preference)
			}
		}
	}
	for _, state := range []string{"locale-v1:unknown:invoice_amount", "locale-v1:ru", "locale-v1:ru:custom_prompt"} {
		if got, _ := unpackSessionPrompt(state); got != "" {
			t.Fatal("invalid stored prompt used")
		}
	}
	d := dialog{locale: russian, update: update{locale: russian}}
	s := session{projectID: "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", revision: 4, prompt: invoiceAmount}
	choice, err := d.navigate(t.Context(), &s, intent{View: "set_language", Language: chinese})
	if err != nil || s.preference != chinese || !strings.Contains(choice.text, "语言已更新") ||
		s.projectID != "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" || s.revision != 4 || s.prompt != "" {
		t.Fatalf("language choice changed session scope: %+v", s)
	}
	auto, err := d.navigate(t.Context(), &s, intent{View: "set_language"})
	if err != nil || s.preference != "" || !strings.Contains(auto.text, "Язык обновлён") {
		t.Fatal("Auto did not restore Telegram's current language")
	}
}

func TestLocalizedCardsAndInvoiceWire(t *testing.T) {
	for _, tc := range []struct {
		locale  language
		id      string
		paid    string
		invoice string
		search  string
		open    string
	}{
		{english, "Your Telegram ID", "Paid", "Review the invoice", "Find a project", "Open payment"},
		{russian, "Ваш Telegram ID", "Оплачен", "Проверьте счёт", "Найти проект", "Открыть оплату"},
		{chinese, "你的 Telegram ID", "已付款", "核对账单", "查找项目", "打开付款页"},
	} {
		t.Run(string(tc.locale), func(t *testing.T) {
			l := tc.locale
			store := &testDirectory{}
			d := dialog{directory: store, locale: l}
			p := Project{Name: "Studio"}
			id := l.idScreen(23)
			order := l.orderCard("Studio", Order{ID: "ord_23", Status: "paid", Asset: "USD", Amount: "25.50"}, time.Now())
			reviewIntent := intent{View: "invoice_review", Amount: "25.50"}
			invoice, err := d.invoiceScreen(t.Context(), &session{}, p, reviewIntent, store)
			search := l.welcome([]Project{p}, nil)
			payment, payErr := d.paymentLinkScreen(p, "25.50", "https://checkout.example.invalid/pay", "Paid")
			if err != nil || payErr != nil || !strings.Contains(id.text, tc.id) ||
				order.rich == "" || !strings.Contains(order.rich, tc.paid) || !strings.Contains(order.text, "25.50 USD") ||
				!strings.Contains(invoice.text, tc.invoice) || !strings.Contains(invoice.text, "25.50 USD") ||
				!strings.Contains(payment.linkKeyboard()[0][0].Text, tc.open) {
				t.Fatal("unexpected localized text or payment coordinates")
			}
			keyboard, err := search.keyboard(true, func(intent) (string, error) { return "handle", nil })
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range keyboard {
				for _, b := range row {
					if strings.Contains(b.Text, tc.search) && b.Switch == "projects?search=" {
						return
					}
				}
			}
			t.Fatal("localized search changed the server action")
		})
	}
}

func TestAllPhrasesAreAvailable(t *testing.T) {
	for key, text := range phrases {
		if text.en == "" || text.ru == "" || text.zh == "" {
			t.Errorf("missing translation for %s", key)
		}
	}
	wire := inlineReply("", "query1")
	var payload struct {
		Button struct{ Text string } `json:"button"`
	}
	if json.Unmarshal(wire.Payload, &payload) != nil || !strings.Contains(payload.Button.Text, "Open search") {
		t.Fatal("missing language must default to English")
	}
}
