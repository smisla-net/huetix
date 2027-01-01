package owner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestCommandRosterCapacity(t *testing.T) {
	var r commandRoster
	for i := 1; i <= 500; i++ {
		if !r.apply(commandMember{ID: fmt.Sprint(i), Stats: true}, false) {
			t.Fatal(i)
		}
	}
	extra := commandMember{ID: "501", Orders: true}
	if r.apply(extra, false) || !r.apply(commandMember{ID: "1"}, true) || !r.apply(extra, false) || len(r.Members) != 500 || r.Members[0] != extra {
		t.Fatal("revoke must free one slot")
	}
	if !r.apply(commandMember{ID: "501"}, true) || !r.apply(extra, false) || r.Members[0] != extra || len(r.Members) != 500 {
		t.Fatal("regrant failed")
	}
}

type commandTransport func(*http.Request) (*http.Response, error)

func (f commandTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCommandDispatchPostgres(t *testing.T) {
	ctx := t.Context()
	db := isolatedDashboardPostgres(t, ctx)
	db.SetMaxOpenConns(3)
	box, err := botCipher(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	token := "123456:" + strings.Repeat("a", 32)
	sealed := box.Seal(nil, nil, []byte(token), []byte("shop:111"))
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE SCHEMA huetix_coss;
 CREATE TABLE huetix_coss.preferences(scope text,section text,revision bigint,settings jsonb,changed_at timestamptz default now()-interval '1 minute',sealed bytea,PRIMARY KEY(scope,section));
 CREATE TABLE huetix_coss.command_bots(scope text PRIMARY KEY,revision bigint,bot text,cursor_id bigint);
 INSERT INTO huetix_coss.command_bots VALUES('shop',1,'123456',0);
 INSERT INTO huetix_coss.preferences(scope,section,revision,settings) VALUES('shop','command-access-v1',1,'{"channel":1,"revision":1,"members":[{"id":"222","stats":true}]}');
 CREATE SCHEMA huetix_m0;
 CREATE TABLE huetix_m0.projects(id text,owner_username text);
 INSERT INTO huetix_m0.projects VALUES('shop','operator'),('foreign','another-owner');
 CREATE TABLE huetix_m0.orders (project_id text, trade_id text, external_order_id text, price_usd numeric(12,2), status text, created_at timestamptz, expires_at timestamptz);
 INSERT INTO huetix_m0.orders VALUES
 ('shop','trade-shop','synthetic-order',12.34,'paid',now()-interval '1 minute',now()+interval '1 hour'),
 ('foreign','trade-foreign','synthetic-order',99.99,'paid',now()-interval '1 minute',now()+interval '1 hour');
 CREATE SCHEMA huetix_utxo;
 CREATE TABLE huetix_utxo.invoices (network text, trade_id text, project_id text, external_order_id text, price_usd numeric(12,2), created_at timestamptz, last_eligible_height bigint, after_height bigint);
 CREATE TABLE huetix_utxo.cursor (network text,height bigint);
 CREATE TABLE huetix_utxo.callback_outbox (trade_id text, project_id text, event_id bigint);
 CREATE TABLE huetix_utxo.observations (trade_id text,height bigint);
 CREATE TABLE huetix_m0.paylinks(id text,project_id text,owner_username text,request_id text UNIQUE,methods text,fixed_amount text);`)
	exec(`INSERT INTO huetix_coss.preferences(scope,section,revision,settings,sealed) VALUES('shop','telegram',1,'{"revision":1,"enabled":true,"commands":true,"links":true,"chat":"111","checkout_origin":"https://pay.example.org"}',$1)`, sealed)
	previous := workspaceBot
	defer func() { workspaceBot = previous }()
	sent := 0
	workspaceBot = &http.Client{Transport: commandTransport(func(req *http.Request) (*http.Response, error) {
		body := `{"ok":true}`
		if strings.HasSuffix(req.URL.Path, "/getUpdates") {
			var updates []commandUpdate
			for i, cmd := range []string{"/help", "/help", "/link 12 usdt.bep20", "/help", "/help"} {
				u := commandUpdate{ID: int64(i + 1)}
				m := &u.Message
				m.Text = cmd
				m.Date = time.Now().Unix()
				m.Chat.Kind = "private"
				m.Chat.ID = 222
				m.From.ID = 222
				switch i {
				case 0:
					m.Chat.Kind = "group"
				case 1:
					m.From.ID = 333
				case 3:
					m.Date -= 90
				}
				updates = append(updates, u)
			}
			encoded, _ := json.Marshal(updates)
			body = `{"ok":true,"result":` + string(encoded) + "}"
		} else {
			var msg map[string]string
			if json.NewDecoder(req.Body).Decode(&msg) != nil || msg["chat_id"] != "222" || msg["text"] != "Huetix · /stats" {
				t.Fatal("incorrect destination or permissions")
			}
			// NOWAIT from an independent connection must observe an in-flight dispatch.
			if _, err := db.ExecContext(ctx, `SELECT revision FROM huetix_coss.preferences WHERE scope='shop' AND section='command-access-v1' FOR UPDATE NOWAIT`); err == nil || !strings.Contains(err.Error(), "55P03") {
				t.Fatalf("revocation not serialized: %v", err)
			}
			sent++
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	pollCommands(ctx, db, box, "shop", true)
	if sent != 1 {
		t.Fatalf("sent %d", sent)
	}
	// Preserve existing grants in storage while hiding unavailable commands on
	// invoice-only checkout hosts, for the primary chat and an authorized member.
	exec(`UPDATE huetix_coss.preferences SET settings=jsonb_set(settings,'{members,0,links}','true') WHERE section='command-access-v1'`)
	var replies []string
	var recipients []string
	var updates []commandUpdate
	for _, id := range []int64{111, 222} {
		for _, cmd := range []string{"/help", "/link 12 usdt.bep20"} {
			u := commandUpdate{ID: int64(10 + len(updates))}
			u.Message.Text = cmd
			u.Message.Date = time.Now().Unix()
			u.Message.Chat.Kind = "private"
			u.Message.Chat.ID = id
			u.Message.From.ID = id
			updates = append(updates, u)
		}
	}
	normalBot := workspaceBot
	workspaceBot = &http.Client{Transport: commandTransport(func(req *http.Request) (*http.Response, error) {
		body := `{"ok":true}`
		if strings.HasSuffix(req.URL.Path, "/getUpdates") {
			encoded, _ := json.Marshal(updates)
			body = `{"ok":true,"result":` + string(encoded) + "}"
		} else {
			var msg map[string]string
			if json.NewDecoder(req.Body).Decode(&msg) != nil {
				t.Fatal("invalid command response")
			}
			replies = append(replies, msg["text"])
			recipients = append(recipients, msg["chat_id"])
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	pollCommands(ctx, db, box, "shop", false)
	var created int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM huetix_m0.paylinks").Scan(&created); err != nil || created != 0 {
		t.Fatal("invoice-only command issued offer", created, err)
	}
	if len(replies) != 2 || !strings.Contains(replies[0], "/orders") || !strings.Contains(replies[1], "/stats") || strings.Contains(strings.Join(replies, " "), "/link") {
		t.Fatal("invoice-only command help", replies)
	}
	// The same saved grants on an ordinary host must issue both links.
	for i := range updates {
		updates[i].ID += 10
	}
	replies = nil
	pollCommands(ctx, db, box, "shop", true)
	if len(replies) != 4 || !strings.Contains(replies[0], "/link") || !strings.Contains(replies[2], "/link") ||
		!strings.HasPrefix(replies[1], "https://pay.example.org/pay/link/") || !strings.HasPrefix(replies[3], "https://pay.example.org/pay/link/") {
		t.Fatal("ordinary command issuance", replies)
	}
	updates = nil
	for i, command := range []struct {
		user int64
		text string
	}{
		{111, "/orders paid synthetic-order"},
		{222, "/orders paid synthetic-order"},
		{222, "/stats"},
		{333, "/stats"},
	} {
		u := commandUpdate{ID: int64(30 + i)}
		u.Message.Text = command.text
		u.Message.Date = time.Now().Unix()
		u.Message.Chat.Kind = "private"
		u.Message.Chat.ID = command.user
		u.Message.From.ID = command.user
		updates = append(updates, u)
	}
	replies, recipients = nil, nil
	pollCommands(ctx, db, box, "shop", true)
	if len(replies) != 2 || recipients[0] != "111" || recipients[1] != "222" ||
		replies[0] != "Huetix · /orders\ntrade-shop · 12.34 USD · paid" ||
		replies[1] != "Huetix · /stats\n24 h · USD · 1 / paid 1" {
		t.Fatal("commands returned an incorrect project summary or escaped the saved grant", replies)
	}
	// The provider replay is fenced by the persisted cursor.
	pollCommands(ctx, db, box, "shop", true)
	if len(replies) != 2 {
		t.Fatal("previously processed commands sent a second reply")
	}
	workspaceBot = normalBot
	exec(`UPDATE huetix_coss.preferences SET revision=2,settings='{"channel":1,"revision":2,"members":[]}' WHERE section='command-access-v1'`)
	dispatchCommand(ctx, db, "shop", 1, 1, token, "222", "stale")
	if sent != 1 {
		t.Fatal("revoked message")
	}
	p := workspacePrefs{Revision: 1, ChannelOptions: ChannelOptions{Origin: "https://pay.example.org"}}
	if botLink(ctx, db, p, "shop", 1, 90, "12", "usdt.bep20") != "" {
		t.Fatal("revoked link")
	}
	if botLink(ctx, db, p, "shop", 0, 91, "12", "usdt.bep20") == "" {
		t.Fatal("primary link unavailable")
	}
	var count int
	if err := db.QueryRowContext(context.Background(), "SELECT count(*) FROM huetix_m0.paylinks").Scan(&count); err != nil || count != 3 {
		t.Fatal("unexpected link count", count, err)
	}
}
