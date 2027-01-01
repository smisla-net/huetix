package telegrambot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

func TestCursorIsSingleUse(t *testing.T) {
	now := time.Now()
	for _, test := range []struct {
		rev  int64
		age  time.Duration
		want bool
	}{{8, time.Second, true}, {8, -time.Second, false}, {9, time.Second, false}, {8, 168 * time.Hour, false}} {
		c := cursor{8, 89, now.Add(-test.age)}
		if _, got := c.request(test.rev, now)["offset"]; got != test.want {
			t.Fatal("unexpected offset admission")
		}
		if _, got := c.request(8, now)["offset"]; got {
			t.Fatal("reusable hint")
		}
	}
}
func TestReceiverWireChecks(t *testing.T) {
	for _, raw := range []string{`{"a":1,"a":2}`, `{"a":{"x":1,"x":1}}`, `{}{}`, `{"a":[]`, `[] trailing`} {
		if uniqueJSON([]byte(raw)) {
			t.Fatal("ambiguous JSON was accepted")
		}
	}
	if !uniqueJSON([]byte(`{"a":[{"id":1},{"id":2}]}`)) {
		t.Fatal("valid JSON rejected")
	}
}

type fakeTelegram struct {
	t                                       *testing.T
	url, secret, last                       string
	inline                                  string
	deleted                                 int64
	loseCard                                bool
	rejectRich                              bool
	batch                                   []json.RawMessage
	offsets                                 []int64
	interrupted, revoked, failAck, loseLink bool
	flood                                   bool
	drops, sends                            int
	commandMenus                            map[string]string
}

func (f *fakeTelegram) RoundTrip(req *http.Request) (*http.Response, error) {
	f.t.Helper()
	if req.Method != "POST" || req.URL.Scheme != "https" || req.URL.Host != "api.telegram.org" {
		f.t.Fatal("unexpected destination")
	}
	var args map[string]any
	if json.NewDecoder(req.Body).Decode(&args) != nil {
		f.t.Fatal("bad wire request")
	}
	status := 200
	var result any = true
	switch path.Base(req.URL.Path) {
	case "getMe":
		if f.revoked && strings.Contains(req.URL.Path, strings.Repeat("A", 30)) {
			status = 401
		}
		bot := int64(1234567)
		if strings.Contains(req.URL.Path, "bot7654321:") {
			bot = 7654321
		}
		result = map[string]any{"is_bot": true, "id": bot, "username": "StudioTestBot", "supports_inline_queries": true}
	case "getWebhookInfo":
		result = map[string]any{"url": f.url}
	case "setWebhook", "deleteWebhook":
		if args["drop_pending_updates"] != false {
			f.drops++
		}
		f.url, _ = args["url"].(string)
		f.secret, _ = args["secret_token"].(string)
	case "setMyCommands":
		scope, _ := args["scope"].(map[string]any)
		languageCode, _ := args["language_code"].(string)
		commands, _ := args["commands"].([]any)
		if scope["type"] != "all_private_chats" || len(commands) != 9 {
			f.t.Fatal("unexpected private command set")
		}
		var recovery bool
		var description string
		for _, value := range commands {
			command, _ := value.(map[string]any)
			switch command["command"] {
			case "last":
				recovery = true
			case "language":
				description, _ = command["description"].(string)
			}
		}
		if !recovery || description == "" {
			f.t.Fatal("missing recovery or language command")
		}
		if f.commandMenus == nil {
			f.commandMenus = make(map[string]string)
		}
		f.commandMenus[languageCode] = description
	case "getUpdates":
		if f.url != "" {
			f.t.Fatal("polling over webhook")
		}
		offset, _ := args["offset"].(float64)
		f.offsets = append(f.offsets, int64(offset))
		if f.interrupted {
			return nil, errors.New("connection interrupted")
		}
		result = f.batch
		if f.batch == nil {
			result = []int{}
		}
	case "answerCallbackQuery":
		if f.failAck {
			status = 400
		}
	case "deleteMessage":
		f.deleted = int64(args["message_id"].(float64))
		if f.failAck {
			status = 400
		}
	case "answerInlineQuery":
		b, _ := json.Marshal(args)
		f.inline = string(b)
	case "sendMessage", "sendRichMessage", "editMessageText":
		if f.loseCard && args["rich_message"] != nil {
			return nil, errors.New("card response lost")
		}
		if f.rejectRich && args["rich_message"] != nil {
			status = 400
			break
		}
		raw, _ := json.Marshal(args)
		f.last = string(raw)
		f.sends++
		if f.loseLink && strings.Contains(f.last, "/pay/checkout/") {
			return nil, errors.New("reply not confirmed")
		}
		if f.flood {
			status = 429
		}
		msg := args["message_id"]
		if msg == nil {
			msg = 42
		}
		result = map[string]any{"chat": map[string]any{"id": args["chat_id"], "type": "private"}, "message_id": msg}
	default:
		f.t.Fatal("unexpected telegram action")
	}
	reply := map[string]any{"ok": true, "result": result}
	if status != 200 {
		reply = map[string]any{"ok": false, "error_code": status}
	}
	if status == 429 {
		reply["parameters"] = map[string]any{"retry_after": 75}
	}
	raw, _ := json.Marshal(reply)
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(string(raw))), Header: make(http.Header)}, nil
}
func TestPrivateCommandMenusByLanguage(t *testing.T) {
	provider := &fakeTelegram{t: t}
	client := api{client: &http.Client{Transport: provider}}
	if err := client.commands(t.Context(), "1234567:"+strings.Repeat("A", 32)); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"": "🌐 Language", "ru": "🌐 Язык", "zh": "🌐 语言"}
	if len(provider.commandMenus) != len(want) {
		t.Fatal("unexpected language set")
	}
	for code, description := range want {
		if provider.commandMenus[code] != description {
			t.Fatalf("unexpected /language description for %q", code)
		}
	}
}

func command(id, user int64, input, button string) json.RawMessage {
	actor := map[string]any{"id": user, "is_bot": false, "language_code": "ru"}
	msg := map[string]any{"message_id": id, "date": time.Now().Unix(), "chat": map[string]any{"type": "private", "id": user}}
	u := map[string]any{"update_id": id}
	if button == "" {
		msg["text"], msg["from"] = input, actor
		u["message"] = msg
	} else {
		msg["text"], msg["from"] = "Huetix", map[string]any{"id": 1234567, "is_bot": true}
		u["callback_query"] = map[string]any{"id": idText(id), "chat_instance": "19", "from": actor, "message": msg, "data": button}
	}
	raw, _ := json.Marshal(u)
	return raw
}
func (f *fakeTelegram) button(label string) string {
	f.t.Helper()
	var msg struct {
		Markup struct {
			Rows [][]struct {
				Text string
				Data string `json:"callback_data"`
			} `json:"inline_keyboard"`
		} `json:"reply_markup"`
	}
	if json.Unmarshal([]byte(f.last), &msg) != nil {
		f.t.Fatal("missing screen")
	}
	for _, row := range msg.Markup.Rows {
		for _, b := range row {
			if strings.Contains(b.Text, label) {
				return b.Data
			}
		}
	}
	f.t.Fatalf("missing button %s", label)
	return ""
}

// A fresh issuance disabled peer-only fixture with install.psql applied by the
// unrelated migration identity. No Internet access or Telegram credential.
func TestReceiverInstalled(t *testing.T) {
	dsn := os.Getenv("HUETIX_TELEGRAM_BOT_FIXTURE")
	if dsn == "" {
		t.Skip("requires disposable Telegram installation")
	}
	if dsn != "host=/shared/pg port=5432 user=tg_grant_read_installed_runtime dbname=huetix_tg_grant_read_installed_disposable sslmode=disable" {
		t.Fatal("wrong fixture")
	}
	ctx := t.Context()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("fixture unavailable")
	}
	defer db.Close()
	var fresh bool
	if db.QueryRowContext(ctx, `SELECT shobj_description(oid,'pg_database')='huetix-test:telegram-grant-read-installed:v1' AND current_user='tg_grant_read_installed_runtime' AND NOT EXISTS(SELECT 1 FROM huetix_m0.projects) AND inet_server_addr() IS NULL FROM pg_database WHERE datname=current_database()`).Scan(&fresh) != nil || !fresh {
		t.Fatal("not an empty marked fixture")
	}
	write := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []string{"a", "b"} {
		project := "prj_" + strings.Repeat(a, 32)
		address := "0x" + strings.Repeat(a, 40)
		write(`INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture',$2)`, project, "Studio "+a)
		write(`INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES($1,$2,100)`, address, project)
		write(`INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES ($1,1,'https://merchant.example.invalid/paid','synthetic-callback-only')`, project)
		write(`UPDATE huetix_m0.projects SET current_address=$1,callback_version=1 WHERE id=$2`, address, project)
		write(`INSERT INTO huetix_m0.scan_cursors(recipient,height,block_hash,checked) VALUES ($1,100,$2,true)`, address, "0x"+strings.Repeat(a, 64))
	}
	grant := func(a string, user, rev, mask int) {
		t.Helper()
		if len(a) == 1 {
			a = strings.Repeat(a, 32)
		}
		var next int64
		if err := db.QueryRowContext(ctx, `SELECT revision FROM huetix_telegram_manage.set_project_grant($1,'fixture',$2,$3,$4::smallint)`, "prj_"+a, user, rev, mask).Scan(&next); err != nil || next != int64(rev+1) {
			t.Fatalf("grant failed: %v", err)
		}
	}
	grant("a", 23, 0, 4)
	grant("a", 24, 0, 1)
	grant("b", 25, 0, 2)
	f := &fakeTelegram{t: t}
	r, err := open(ctx, db, "fixture", "https://owner.example.org", make([]byte, 32), api{client: &http.Client{Transport: f}})
	if err != nil {
		t.Fatal("receiver admission", err)
	}
	r.Bind(&orderstore.Store{DB: db, CheckoutOrigin: "https://pay.example.org",
		Ready: func(context.Context, string) (bool, error) { return true, nil }, Quote: func(context.Context) (orderstore.Quote, error) {
			return orderstore.Quote{RateUSDPerUSDT: "1", SourceVersion: "fixture", ObservedAt: time.Now().UTC()}, nil
		}})
	configNow := func() config {
		t.Helper()
		c, err := r.read(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	token := "1234567:" + strings.Repeat("A", 32)
	change := func(mode, token string) config {
		t.Helper()
		req := Request{Revision: idText(configNow().rev), Mode: mode, Token: token}
		preview, err := r.Preview(ctx, req)
		if err != nil {
			t.Fatal("preview", err)
		}
		req.Approval = preview.Approval
		if _, err = r.Apply(ctx, req, func() bool { return false }); !errors.Is(err, ErrUnauthorized) {
			t.Fatal("ended session")
		}
		status, err := r.Apply(ctx, req, func() bool { return true })
		if err != nil || status.Mode != mode || status.State == "hold" {
			t.Fatalf("apply %s: %v / %s", mode, err, status.State)
		}
		if _, err = r.Apply(ctx, req, func() bool { return true }); !errors.Is(err, ErrConflict) {
			t.Fatal("replayed approval")
		}
		return configNow()
	}
	f.url = "https://foreign.example.org"
	if _, err = r.Preview(ctx, Request{Revision: "0", Mode: "polling", Token: token}); !errors.Is(err, ErrForeign) {
		t.Fatal("foreign webhook takeover")
	}
	f.url = ""
	first := change("polling", token)
	var pos cursor
	poll := func(batch ...json.RawMessage) {
		t.Helper()
		f.batch = batch
		if err := r.exclusive(ctx, true, func(conn *sql.Conn, c config) error { return r.poll(ctx, conn, c, &pos) }); err != nil {
			t.Fatal("poll", err)
		}
	}
	drain := func(want bool) {
		t.Helper()
		err := r.exclusive(ctx, true, func(conn *sql.Conn, c config) error {
			did, err := r.dispatch(ctx, conn, c)
			if did != want {
				t.Fatalf("dispatch %t, want %t: %v", did, want, err)
			}
			return err
		})
		if err != nil {
			t.Fatal("dispatch", err)
		}
	}
	poll(command(91000, 23, "/start", ""))
	poll()
	poll(command(5, 25, "/start", ""))
	if fmt.Sprint(f.offsets) != "[0 91001 0]" {
		t.Fatal("stale polling hint")
	}
	change("webhook", "")
	if f.url == "" || len(f.secret) != 32 {
		t.Fatal("registration")
	}
	webhook := func(raw []byte, secret string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", f.url, strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Telegram-Bot-Api-Secret-Token", secret)
		r.Webhook(w, req)
		if w.Code != want {
			t.Fatalf("webhook %d want %d", w.Code, want)
		}
	}
	webhook(command(91000, 23, "/start", ""), f.secret, 200)
	drain(true)
	create := f.button("Создать ссылку")
	drain(true)
	if !strings.Contains(f.last, "Studio b") || strings.Contains(f.last, "Studio a") {
		t.Fatal("project isolation")
	}
	drain(false)
	push := func(raw []byte) { t.Helper(); webhook(raw, f.secret, 200); drain(true) }
	webhook(command(6, 23, "", create), strings.Repeat("Z", 32), 404)
	push(command(6, 23, "", create))
	push(command(7, 23, "27.40", ""))
	confirm := f.button("Создать ссылку")
	f.loseLink = true
	push(command(8, 23, "", confirm))
	if configNow().delivery != "unknown" || !strings.Contains(f.last, "/pay/checkout/") {
		t.Fatal("expected ambiguous link delivery")
	}
	f.loseLink = false
	f.failAck = true
	webhook(command(8, 23, "", confirm), f.secret, 200)
	drain(false)
	push(command(9, 23, "", confirm))
	push(command(10, 23, "/last", ""))
	if !strings.Contains(f.last, "https://pay.example.org/pay/checkout/") || configNow().delivery != "accepted" {
		t.Fatal("link recovery")
	}
	push(command(11, 24, "/start", ""))
	if strings.Contains(f.last, "Создать ссылку") {
		t.Fatal("read granted issuance")
	}
	push(command(12, 24, "/orders", ""))
	var trade string
	if db.QueryRowContext(ctx, "SELECT trade_id FROM huetix_m0.orders").Scan(&trade) != nil {
		t.Fatal("missing trade")
	}
	push(command(120, 24, "", f.button(trade[len(trade)-8:])))
	if !strings.Contains(f.last, trade) || !strings.Contains(f.last, "27.4") || strings.Contains(f.last, "Studio b") {
		t.Fatal("order projection")
	}
	// The admission limit is in characters. A non-ASCII search must not
	// strand the queue and block a different project behind it.
	push(command(121, 24, "/orders "+strings.Repeat("界", 120), ""))
	if !strings.Contains(f.last, "Заказы не найдены") {
		t.Fatal("unicode search")
	}
	push(command(13, 25, "/metrics", ""))
	if strings.Contains(f.last, "27.4") || !strings.Contains(f.last, "Studio b") {
		t.Fatal("metrics isolation")
	}
	push(command(14, 23, "/start", ""))
	stale := f.button("Создать ссылку")
	grant("a", 23, 1, 0)
	push(command(15, 23, "", stale))
	if strings.Contains(f.last, "Введите сумму") || strings.Contains(f.last, "checkout/") || configNow().delivery != "accepted" {
		t.Fatal("revocation or callback receipt")
	}
	push(command(16, 23, "/last", ""))
	if strings.Contains(f.last, "checkout/") {
		t.Fatal("disclosure after revocation")
	}
	var checked bool
	if db.QueryRowContext(ctx, `SELECT count(*)=1 AND bool_and(project_id=$1 AND price_usd=27.4) AND NOT EXISTS(SELECT 1 FROM huetix_telegram_bot.inbox WHERE payload IS NOT NULL) FROM huetix_m0.orders`, "prj_"+strings.Repeat("a", 32)).Scan(&checked) != nil || !checked {
		t.Fatal("invoice count or retained inbox")
	}
	testInlineReceiver(t, db, r, f, push, grant)
	change("polling", "")
	poll()
	if f.offsets[len(f.offsets)-1] != 0 || f.drops != 0 || f.url != "" {
		t.Fatal("unsafe cutover")
	}
	f.interrupted = true
	poll()
	if c := configNow(); !c.flight || c.status().State != "interrupted" {
		t.Fatal("unknown poll was released")
	}
	if _, err = r.Preview(ctx, Request{Revision: idText(configNow().rev), Mode: "polling"}); !errors.Is(err, ErrConflict) {
		t.Fatal("unconfirmed poll takeover")
	}
	f.revoked = true
	f.interrupted = false
	rotated := change("polling", "1234567:"+strings.Repeat("B", 32))
	if first.epoch != rotated.epoch || rotated.gen != first.gen+1 {
		t.Fatal("rotation lost identity")
	}
	poll(command(91000, 23, "/start", ""))
	drain(false)
	change("off", "")
	other := change("polling", "7654321:"+strings.Repeat("C", 32))
	if other.epoch == first.epoch {
		t.Fatal("replacement reused contact epoch")
	}
	poll(command(91000, 24, "/orders", ""))
	drain(true)
	if strings.Contains(f.last, "27.4") || !strings.Contains(f.last, "/start") {
		t.Fatal("replacement contact")
	}
	f.flood = true
	poll(command(91001, 24, "/start", ""))
	drain(true)
	if configNow().status().Delivery != "paused" {
		t.Fatal("missing local flood pause")
	}
	poll(command(91002, 25, "/start", ""))
	drain(false)
	var retained bool
	if db.QueryRowContext(ctx, `SELECT count(*)=1 FROM huetix_telegram_bot.inbox WHERE payload IS NOT NULL AND update_id=91002`).Scan(&retained) != nil || !retained {
		t.Fatal("outbound pause stopped durable intake")
	}
}
