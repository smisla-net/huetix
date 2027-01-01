package telegrambot

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

type inlineArticles struct {
	Personal bool   `json:"is_personal"`
	Cache    int    `json:"cache_time"`
	Next     string `json:"next_offset"`
	Results  []struct {
		ID, Title, Description string
		Content                struct {
			Text string `json:"message_text"`
		} `json:"input_message_content"`
	} `json:"results"`
}

func testInlineReceiver(t *testing.T, db *sql.DB, r *Runtime, f *fakeTelegram, push func([]byte), grant func(string, int, int, int)) {
	t.Helper()
	ctx := t.Context()
	var seq int64 = 1000
	query := func(user int64, scope, term, offset string, want int) inlineArticles {
		t.Helper()
		seq++
		raw, _ := json.Marshal(map[string]any{"update_id": seq, "inline_query": map[string]any{"id": idText(seq), "from": map[string]any{"id": user, "is_bot": false, "language_code": "ru"}, "chat_type": scope, "query": term, "offset": offset}})
		f.inline = ""
		push(raw)
		var response inlineArticles
		if json.Unmarshal([]byte(f.inline), &response) != nil || !response.Personal || response.Cache != 0 || len(response.Results) != want || len(response.Next) > 64 {
			t.Fatalf("inline %q: expected %d, got %d", term, want, len(response.Results))
		}
		for _, v := range response.Results {
			if v.Content.Text != "/"+v.ID || len(v.ID) > 32 || strings.Contains(v.ID, "prj_") || strings.Contains(v.ID, "demo-") {
				t.Fatal("object identity in outgoing command")
			}
		}
		return response
	}
	choose := func(user int64, cmd string) int64 {
		t.Helper()
		seq++
		b := strings.Replace(string(command(seq, user, cmd, "")), `"text":`, `"via_bot":{"id":1234567,"is_bot":true},"text":`, 1)
		push(json.RawMessage(b))
		return seq
	}
	query(26, "sender", "projects?search=", "", 0)
	query(24, "group", "projects?search=", "", 0)
	query(24, "private", "projects?search=", "", 0)
	query(25, "sender", "orders?search=", "", 0)
	// More than two pages of real authorised SQL projections.
	for i := 1; i <= 103; i++ {
		suffix := fmt.Sprintf("%032x", i)
		if _, err := db.ExecContext(ctx, "INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture',$2)", "prj_"+suffix, fmt.Sprintf("Киоск %03d", i)); err != nil {
			t.Fatal(err)
		}
		grant(suffix, 24, 0, 2)
	}
	a := query(24, "sender", "projects?search=киоск", "", 50)
	b := query(24, "sender", "projects?search=киоск", a.Next, 50)
	c := query(24, "sender", "projects?search=киоск", b.Next, 3)
	if c.Next != "" || a.Next == "" || b.Next == "" || !strings.Contains(c.Results[2].Title, "103") {
		t.Fatal("project continuation")
	}
	query(24, "sender", "projects?search=other", a.Next, 0)
	query(25, "sender", "projects?search=киоск", a.Next, 0)
	studio := query(24, "sender", "projects?search=Studio", "", 1)
	sel := studio.Results[0].Content.Text
	choose(25, sel)
	if !strings.Contains(f.last, "устарел") {
		t.Fatal("foreign selector")
	}
	if id := choose(24, sel); f.deleted != id || !strings.Contains(f.last, "Studio a") || !strings.Contains(f.last, "switch_inline_query_current_chat") {
		t.Fatal("selection not resolved or not deleted")
	}
	choose(24, sel)
	if !strings.Contains(f.last, "устарел") {
		t.Fatal("selector replay")
	}
	makeOrder := func(i int) {
		t.Helper()
		_, _, err := r.orders.Create(ctx, "prj_"+strings.Repeat("a", 32), orderstore.Intent{ExternalOrderID: fmt.Sprintf("demo-%03d", i), PriceUSD: fmt.Sprintf("%d.75", i+5)})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 105; i++ {
		makeOrder(i)
	}
	first := query(24, "sender", "orders?status=waiting&search=demo-", "", 50)
	time.Sleep(1100 * time.Millisecond)
	makeOrder(106)
	second := query(24, "sender", "orders?status=waiting&search=demo-", first.Next, 50)
	third := query(24, "sender", "orders?status=waiting&search=demo-", second.Next, 5)
	seen := make(map[string]bool)
	for _, page := range []inlineArticles{first, second, third} {
		for _, item := range page.Results {
			if seen[item.Description] || strings.Contains(item.Title, "111.75 ") || !strings.Contains(item.Title, "USD") {
				t.Fatal("new order shifted existing page")
			}
			seen[item.Description] = true
		}
	}
	if third.Next != "" || len(seen) != 105 {
		t.Fatal("order continuation")
	}
	query(24, "sender", "orders?status=paid&search=", "", 0)
	result := query(24, "sender", "orders?search=demo-007", "", 1)
	id := choose(24, result.Results[0].Content.Text)
	if f.deleted != id || !strings.Contains(f.last, "rich_message") || !strings.Contains(f.last, "12.75") {
		t.Fatal("order rich card")
	}
	f.loseCard = true
	lost := query(24, "sender", "orders?search=demo-004", "", 1)
	choose(24, lost.Results[0].Content.Text)
	if f.deleted != id {
		t.Fatal("removed selector without having a receipt for the replacement")
	}
	f.loseCard = false
	// No data for an expired authorization, even if the result is still open.
	result = query(24, "sender", "orders?search=demo-006", "", 1)
	grant("a", 24, 1, 0)
	choose(24, result.Results[0].Content.Text)
	if strings.Contains(f.last, "11.75") || !strings.Contains(f.last, "недоступ") {
		t.Fatal("revoked result")
	}
	f.rejectRich = true
	seq++
	push(command(seq, 25, "/metrics", ""))
	if strings.Contains(f.last, "rich_message") || !strings.Contains(f.last, "Статистика") {
		t.Fatal("fallback was not readable")
	}
	f.rejectRich = false
}
