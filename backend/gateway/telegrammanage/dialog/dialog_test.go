package dialog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/telegrammanage"
)

func TestPrivateUpdateEligibility(t *testing.T) {
	direct := `{"update_id":1,"message":{"date":1700000000,"message_id":7,"from":{"id":23,"is_bot":false},"chat":{"id":23,"type":"private"},"text":"/orders A32","entities":[{"offset":0,"length":7,"type":"bot_command"}]}}`
	callback := `{"update_id":2,"callback_query":{"id":"cb","from":{"id":23,"is_bot":false},"message":{"date":1700000000,"message_id":7,"from":{"id":4,"is_bot":true},"chat":{"id":23,"type":"private"},"text":"Huetix"},"chat_instance":"ci","data":"d_viHfk-bq_4DcG_-DDOe1Fg"}}`
	cases := []struct {
		name, wire string
		ok         bool
	}{
		{"direct command", direct, true},
		{"private search", strings.Replace(strings.Replace(direct, "/orders A32", "Гамма", 1), `,"entities":[{"offset":0,"length":7,"type":"bot_command"}]`, "", 1), true},
		{"private callback", callback, true},
		{"recovery command", strings.Replace(strings.Replace(direct, "/orders A32", "/last", 1), `"length":7`, `"length":5`, 1), true},
		{"group command", strings.Replace(direct, `"type":"private"`, `"type":"group"`, 1), false},
		{"forward", strings.Replace(direct, `"text":`, `"forward_origin":{"type":"user"},"text":`, 1), false},
		{"foreign chat", strings.Replace(direct, `"chat":{"id":23`, `"chat":{"id":24`, 1), false},
		{"wrong bot", strings.Replace(callback, `"id":4,"is_bot":true`, `"id":5,"is_bot":true`, 1), false},
		{"inline callback", strings.Replace(callback, `"chat_instance":"ci"`, `"inline_message_id":"x"`, 1), false},
		{"inaccessible callback message", strings.Replace(callback, `1700000000`, "0", 1), false},
		{"forged handle shape", strings.Replace(callback, "d_viHfk-bq_4DcG_-DDOe1Fg", "project-id:23", 1), false},
		{"duplicate key", strings.Replace(direct, `"date":`, `"date":12,"date":`, 1), false},
		{"unknown command", strings.Replace(direct, "/orders", "/secret", 1), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ValidUpdate([]byte(tc.wire), 4); got != tc.ok {
				t.Fatalf("ValidUpdate = %v, want %v", got, tc.ok)
			}
		})
	}
}

func TestInlineReplyExposesOnlyPrivateDeepLink(t *testing.T) {
	for _, chat := range []string{"sender", "private", "group", "supergroup", "channel"} {
		wire := `{"update_id":1,"inline_query":{"id":"123","from":{"id":23,"is_bot":false},"query":"Project secret","offset":"","chat_type":"` + chat + `"}}`
		calls, err := Respond(t.Context(), nil, nil, 4, 19, []byte(wire))
		if err != nil || len(calls) != 1 || calls[0].Method != "answerInlineQuery" {
			t.Fatalf("inline %s calls = %v, err = %v", chat, calls, err)
		}
		var reply map[string]json.RawMessage
		if err := json.Unmarshal(calls[0].Payload, &reply); err != nil {
			t.Fatal(err)
		}
		if string(reply["results"]) != "[]" || string(reply["is_personal"]) != "true" ||
			string(reply["cache_time"]) != "0" || !strings.Contains(string(reply["button"]), `"start_parameter":"huetix"`) ||
			strings.Contains(string(calls[0].Payload), "Project secret") {
			t.Fatalf("inline reply = %s", calls[0].Payload)
		}
	}
}

type testDirectory struct {
	projects    []Project
	orderCalls  int
	orderOffset int
	orderSearch string
	invoice     []intent
	recovered   []intent
	invoiceErr  error
}

func (f *testDirectory) Projects(context.Context, *sql.Tx, int64) ([]Project, error) {
	return f.projects, nil
}

func (f *testDirectory) Orders(_ context.Context, _ *sql.Tx, scope, search string, offset, limit int) (OrderPage, error) {
	f.orderCalls++
	f.orderOffset, f.orderSearch = offset, search
	if len(f.projects) == 0 || scope != f.projects[0].ID || limit != orderPageSize {
		return OrderPage{}, errors.New("orders scoped to wrong project")
	}
	return OrderPage{Orders: []Order{{ID: "order-101", Status: "paid"}}}, nil
}

func (f *testDirectory) Order(context.Context, *sql.Tx, string, string) (Order, error) {
	return Order{}, sql.ErrNoRows
}

func (f *testDirectory) Metrics(context.Context, *sql.Tx, string, int) (Metrics, error) {
	return Metrics{}, nil
}

func (f *testDirectory) CreateLink(_ context.Context, _ int64, scope string, revision int64, issueID, amountUSD string) (string, error) {
	f.invoice = append(f.invoice, intent{ProjectID: scope, Revision: revision, IssueID: issueID, Amount: amountUSD})
	return "https://checkout.example.invalid/pay?q=1&lang=ru", f.invoiceErr
}

func (f *testDirectory) ReadLink(_ context.Context, _ int64, scope string, revision int64, issueID, amountUSD string) (string, error) {
	record := intent{ProjectID: scope, Revision: revision, IssueID: issueID, Amount: amountUSD}
	f.recovered = append(f.recovered, record)
	for _, confirmed := range f.invoice {
		if record == confirmed {
			return "https://checkout.example.invalid/pay?q=1&lang=ru", nil
		}
	}
	return "", sql.ErrNoRows
}

func TestNavigationReauthorizesExactProjectAndGrant(t *testing.T) {
	projectA := Project{ID: "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Name: "A", Revision: 3, Mask: telegrammanage.PermitOrdersRead}
	projectB := Project{ID: "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Name: "B", Revision: 9, Mask: telegrammanage.PermitMetricsRead}
	store := &testDirectory{projects: []Project{projectA, projectB}}
	d := dialog{locale: russian, directory: store}
	orders := projectIntent(projectA, "orders")
	orders.Page, orders.Search = 2, "order-101"
	s := session{projectID: projectB.ID, revision: projectB.Revision}
	view, err := d.navigate(t.Context(), &s, orders)
	if err != nil || store.orderCalls != 1 || store.orderOffset != 12 || store.orderSearch != "order-101" ||
		s.projectID != projectA.ID || !strings.Contains(view.text, "Страница 3") {
		t.Fatalf("expected fresh project A read, screen %+v session %+v directory %+v err %v", view, s, store, err)
	}
	store.projects[0].Revision++
	view, err = d.navigate(t.Context(), &s, orders)
	if err != nil || store.orderCalls != 1 || (s != session{}) || !strings.Contains(view.text, "недоступ") {
		t.Fatalf("stale grant produced a read, screen %+v session %+v directory %+v err %v", view, s, store, err)
	}
	view, err = d.navigate(t.Context(), &s, projectIntent(projectB, "orders"))
	if err != nil || store.orderCalls != 1 || !strings.Contains(view.text, "нет доступа") {
		t.Fatalf("foreign capability produced a read, screen %+v directory %+v err %v", view, store, err)
	}
}

func TestProjectSearchPagerAndCapabilityButtons(t *testing.T) {
	projects := []Project{
		{Name: "Альфа 1"}, {Name: "Альфа 2"}, {Name: "Альфа 3"}, {Name: "Альфа 4"},
		{Name: "Альфа 5"}, {Name: "Альфа 6"}, {Name: "Альфа 7"}, {Name: "Омега"},
	}
	for i := range projects {
		projects[i].ID = "prj_" + strings.Repeat("0", 31) + string(rune('1'+i))
	}
	view := russian.projectList(projects, intent{View: "projects", Search: "АЛЬФА"})
	if !strings.Contains(view.text, "1 из 2") || view.rows[6][0].intent.Page != 1 ||
		view.rows[6][0].intent.Search != "АЛЬФА" {
		t.Fatalf("first page = %+v", view)
	}
	view = russian.projectList(projects, view.rows[6][0].intent)
	if !strings.Contains(view.text, "2 из 2") || !strings.Contains(view.rows[0][0].label, "Альфа 7") {
		t.Fatalf("second page = %+v", view)
	}

	p := Project{Name: "Хуэтикс\u202e <a href= evil.example>\n", Mask: telegrammanage.PermitMetricsRead}
	view = (dialog{locale: russian, directory: &testDirectory{}}).projectScreen(p)
	if !strings.Contains(view.text, "Хуэтикс") || strings.Contains(view.text, "\u202e") ||
		strings.Contains(view.text, "evil.example") || len(view.rows[0]) != 1 || view.rows[0][0].intent.View != "metrics" {
		t.Fatalf("metrics-only project screen = %+v", view)
	}
}

func TestInvoiceRequiresExplicitConfirmationAndReusesIntent(t *testing.T) {
	store := &testDirectory{}
	p := Project{ID: "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Name: "A", Revision: 3, Mask: telegrammanage.PermitInvoiceCreate}
	store.projects = []Project{p}
	d := dialog{locale: russian, directory: store}
	i := projectIntent(p, "invoice_review")
	i.Amount = "18.5"
	var s session
	view, err := d.navigate(t.Context(), &s, i)
	if err != nil || len(store.invoice) != 0 || strings.Contains(view.text, "https:") ||
		!strings.Contains(view.text, "18.50 USD") || !strings.Contains(view.text, "USDT · BSC") {
		t.Fatalf("invoice prompt = %+v, calls %v, err %v", view, store.invoice, err)
	}
	confirm := view.rows[0][0].intent
	if confirm.Amount != "18.50" || len(confirm.IssueID) != 32 || view.rows[1][1].intent.View != "project" || view.rows[1][0].intent.View != invoiceAmount {
		t.Fatalf("confirm and cancel actions = %+v", view.rows)
	}

	lost := errors.New("unknown commit")
	store.invoiceErr = lost
	if _, err := d.navigate(t.Context(), &s, confirm); !errors.Is(err, lost) {
		t.Fatalf("unknown outcome must be retried with same intent: %v", err)
	}
	store.invoiceErr = nil
	view, err = d.navigate(t.Context(), &s, confirm)
	if err != nil || len(store.invoice) != 2 || store.invoice[0] != store.invoice[1] ||
		view.paymentURL == "" || !strings.Contains(view.text, "q=1&amp;lang=ru") {
		t.Fatalf("invoice retry = %+v calls %+v err %v", view, store.invoice, err)
	}

	store.projects[0].Revision++
	view, err = d.navigate(t.Context(), &s, confirm)
	if err != nil || len(store.invoice) != 2 || strings.Contains(view.text, "checkout") {
		t.Fatalf("stale invoice confirmation = %+v calls %+v err %v", view, store.invoice, err)
	}
}

func TestUSDNormalization(t *testing.T) {
	for raw, expected := range map[string]string{
		"10": "10.00", "18.5": "18.50", "0.01": "0.01", "1.99": "1.99",
		"0": "", "0.00": "", "-1": "", "01": "", "1,50": "", "1e4": "", "1.999": "",
		"10000000000000000": "",
	} {
		if amount, ok := normalizeUSD(raw); amount != expected || ok != (expected != "") {
			t.Errorf("normalizeUSD(%q) = %q, %v, want %q", raw, amount, ok, expected)
		}
	}
}

func TestMinimalUpdateDropsTransportMetadataAndInlineSearch(t *testing.T) {
	inputs := []struct {
		input   string
		omit    []string
		command string
		text    string
	}{
		{
			input:   `{"update_id":1,"message":{"date":1700000000,"message_id":7,"from":{"id":23,"is_bot":false,"first_name":"RealName"},"chat":{"id":23,"type":"private","username":"RealUsername"},"text":"/search Северная","entities":[{"offset":0,"length":7,"type":"bot_command"}]}}`,
			omit:    []string{"RealName", "RealUsername", "entities", "1700000000"},
			command: "/search",
			text:    "Северная",
		},
		{
			input: `{"update_id":2,"inline_query":{"id":"123","from":{"id":23,"is_bot":false,"username":"RealUsername"},"query":"PrivateSearch","offset":"PrivateOffset","chat_type":"group","location":{"latitude":22,"longitude":33}}}`,
			omit:  []string{"RealUsername", "PrivateSearch", "PrivateOffset", "latitude", "longitude", "group"},
		},
		{
			input: `{"update_id":3,"callback_query":{"id":"cb","from":{"id":23,"is_bot":false},"message":{"date":1700000000,"message_id":7,"from":{"id":4,"is_bot":true},"chat":{"id":23,"type":"private"},"text":"Order information","reply_markup":{"inline_keyboard":[]},"has_protected_content":true},"chat_instance":"TelegramChatInstance","data":"d_viHfk-bq_4DcG_-DDOe1Fg"}}`,
			omit:  []string{"1700000000", "Order information", "reply_markup", "has_protected_content", "TelegramChatInstance"},
		},
	}
	for _, tc := range inputs {
		normalized, ok := MinimalUpdate([]byte(tc.input), 4)
		if !ok {
			t.Fatalf("failed to normalize %s", tc.input)
		}
		for _, omit := range tc.omit {
			if strings.Contains(string(normalized), omit) {
				t.Fatalf("normalized update retained %q: %s", omit, normalized)
			}
		}
		normalizedTwice, ok := MinimalUpdate(normalized, 4)
		if !ok || string(normalizedTwice) != string(normalized) {
			t.Fatalf("second normalization changed the wire: %s vs %s", normalizedTwice, normalized)
		}
		original, _ := parseUpdate([]byte(tc.input), 4)
		parsed, ok := parseUpdate(normalized, 4)
		if !ok || parsed != original || string(parsed.Command) != tc.command || parsed.text != tc.text {
			t.Fatalf("normalized update changed dispatch: %+v vs %+v", parsed, original)
		}
	}
}
