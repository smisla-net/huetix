package dialog

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway/telegrammanage"
)

type dialogFixture struct {
	testDirectory
	grants map[int64][]Project
}

func (f *dialogFixture) Projects(_ context.Context, _ *sql.Tx, userID int64) ([]Project, error) {
	return f.grants[userID], nil
}

func TestPostgresInteractiveDialog(t *testing.T) {
	dsn := os.Getenv("HUETIX_TELEGRAM_DIALOG_TEST_DSN")
	if dsn == "" {
		t.Skip("HUETIX_TELEGRAM_DIALOG_TEST_DSN is required for the PostgreSQL dialog fixture")
	}
	ctx := t.Context()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("could not open dialog fixture")
	}
	defer db.Close()
	var name string
	if db.QueryRowContext(ctx, "SELECT current_database()").Scan(&name) != nil ||
		!strings.HasSuffix(name, "_dialog_fixture") {
		t.Fatal("database name must end with _dialog_fixture")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("could not open fixture transaction")
	}
	schemaCommitted := false
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
		if schemaCommitted {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := db.ExecContext(cleanup, "DROP SCHEMA huetix_telegram_bot CASCADE"); err != nil {
				t.Errorf("could not clean up dialog fixture schema: %v", err)
			}
		}
	}()
	for _, ddl := range []string{"CREATE SCHEMA huetix_telegram_bot", Schema} {
		if _, err = tx.ExecContext(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	projects := make([]Project, 8)
	for i := range projects {
		projects[i] = Project{
			ID: fmt.Sprintf("prj_%032x", i+1), Name: fmt.Sprintf("Studio %d", i+1), Revision: 1,
			Mask: telegrammanage.PermitMetricsRead,
		}
	}
	projects[0].Mask = telegrammanage.PermitOrdersRead
	projects[7].Mask = telegrammanage.PermitInvoiceCreate
	f := &dialogFixture{
		testDirectory: testDirectory{projects: projects},
		grants:        map[int64][]Project{23: projects, 24: {projects[1]}},
	}
	var sequence int64
	epoch := int64(19)
	hint := "ru-RU"
	next := func(user int64, input, handle string) []Call {
		t.Helper()
		sequence++
		raw, valid := MinimalUpdate(fixtureUpdateInLanguage(sequence, user, input, handle, hint), 4)
		if !valid {
			t.Fatal("invalid fixture update")
		}
		calls, err := Respond(ctx, tx, f, 4, epoch, raw)
		if err != nil {
			t.Fatal(err)
		}
		return calls
	}

	inlineFallback := func(scope, expected string) {
		t.Helper()
		sequence++
		raw := fmt.Sprintf(`{"update_id":%d,"inline_query":{"id":"language-test","from":{"id":26,"is_bot":false,"language_code":"zh-CN"},"query":"orders?status=invalid&search=private-term","offset":"","chat_type":%q}}`, sequence, scope)
		normalized, ok := MinimalUpdate([]byte(raw), 4)
		if !ok || strings.Contains(string(normalized), "private-term") {
			t.Fatal("malformed query retained")
		}
		calls, err := Respond(ctx, tx, f, 4, epoch, normalized)
		if err != nil || len(calls) != 1 || calls[0].Method != "answerInlineQuery" ||
			!strings.Contains(string(calls[0].Payload), expected) {
			t.Fatal("unexpected localized inline fallback")
		}
	}

	assertText(t, next(23, "/menu", ""), "/start")
	assertText(t, next(23, "/start", ""), "Выберите проект")
	assertText(t, next(24, "/start", ""), "Studio 2")
	assertText(t, next(25, "/start", ""), "пока нет доступа")

	projectsHandle := findHandle(t, next(23, "/menu", ""), "📁 Проекты")
	list := next(23, "", projectsHandle)
	assertText(t, list, "1 из 2")
	assertText(t, next(24, "", findHandle(t, list, "Studio 1")), "Кнопка устарела")
	page2 := next(23, "", findHandle(t, list, "Дальше"))
	assertText(t, page2, "2 из 2")
	assertText(t, next(23, "", projectsHandle), "Кнопка устарела")

	card := next(23, "", findHandle(t, page2, "Studio 8"))
	assertText(t, card, "Studio 8")
	prompt := next(23, "", findHandle(t, card, "Создать ссылку"))
	assertText(t, prompt, "Введите сумму")
	review := next(23, "27.4", "")
	assertText(t, review, "27.40 USD")
	firstConfirm := findHandle(t, review, "Создать ссылку")
	assertText(t, next(23, "", findHandle(t, review, "Изменить сумму")), "Введите сумму")
	assertText(t, next(23, "", firstConfirm), "Кнопка устарела")
	review = next(23, "27.5", "")
	assertText(t, review, "27.50 USD")
	oldConfirm := findHandle(t, review, "Создать ссылку")
	card = next(23, "", findHandle(t, review, "Отмена"))
	assertText(t, card, "Studio 8")
	assertText(t, next(23, "", oldConfirm), "Кнопка устарела")
	if len(f.invoice) != 0 {
		t.Fatal("cancellation led to issuance")
	}

	next(23, "", findHandle(t, card, "Создать ссылку"))
	review = next(23, "27.4", "")
	confirm := findHandle(t, review, "Создать ссылку")
	issued := next(23, "", confirm)
	assertText(t, issued, "Ссылка на оплату готова")
	assertText(t, issued, checkoutURLText)
	if len(issued) != 2 || issued[1].Method != "sendMessage" ||
		!strings.Contains(string(issued[1].Payload), `"protect_content":true`) ||
		!strings.Contains(string(issued[1].Payload), `"url":"https://checkout.example.invalid/`) || len(f.invoice) != 1 {
		t.Fatalf("expected protected invoice message and one issuance, got %v and %d", issued, len(f.invoice))
	}
	assertText(t, next(23, "", confirm), "Кнопка устарела")
	if len(f.invoice) != 1 {
		t.Fatal("confirmation replay led to issuance")
	}

	hint = "zh-SG"
	assertText(t, next(26, "/start", ""), "欢迎使用")
	chooseLanguage := next(26, "/language", "")
	assertText(t, chooseLanguage, "机器人语言")
	storeEnglish := findHandle(t, chooseLanguage, "English")
	next(27, "/start", "")
	assertText(t, next(27, "", storeEnglish), "此按钮已过期")
	assertText(t, next(26, "", storeEnglish), "Language updated")
	assertText(t, next(26, "/search", ""), "Project search")
	assertText(t, next(26, "irrelevant", ""), "No projects found")

	// The durable dialog disposition commits before the sender obtains the
	// response. The user can recover it from a later transaction without Create.
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	schemaCommitted = true
	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	hint = "ru-BY"
	assertText(t, next(26, "/help", ""), "How to use Huetix")
	inlineFallback("sender", "Open search in Huetix")
	inlineFallback("group", "在 Huetix 中打开搜索")
	chooseLanguage = next(26, "/language", "")
	assertText(t, next(26, "", findHandle(t, chooseLanguage, "Auto")), "Язык обновлён")
	hint = "zh-Hans-CN"
	assertText(t, next(26, "/help", ""), "如何使用 Huetix")
	hint = ""
	assertText(t, next(27, "/help", ""), "How to use Huetix")
	hint = "es-MX"
	assertText(t, next(27, "/help", ""), "How to use Huetix")
	hint = "ru-RU"

	home := next(23, "/start", "")
	assertText(t, home, "последним проектом")
	card = next(23, "", findHandle(t, home, "Studio 8"))
	assertText(t, card, "Studio 8")
	recovered := next(23, "", findHandle(t, card, "Последняя ссылка"))
	assertText(t, recovered, "Последняя ссылка на оплату")
	assertText(t, recovered, checkoutURLText)
	assertText(t, next(23, "/last", ""), checkoutURLText)
	if len(f.invoice) != 1 || len(f.recovered) != 2 ||
		f.recovered[0] != f.invoice[0] || f.recovered[1] != f.invoice[0] {
		t.Fatal("recovery did not look up the same intent twice without issuance")
	}

	f.grants[24] = []Project{projects[7]}
	next(24, "/start", "")
	assertText(t, next(24, "/last", ""), "пока нет сохранённой ссылки")

	epoch++
	assertText(t, next(23, "/start", ""), "Выберите проект")
	next(23, "", findHandle(t, next(23, "/search Studio 8", ""), "Studio 8"))
	assertText(t, next(23, "/last", ""), "пока нет сохранённой ссылки")

	epoch--
	next(23, "/start", "")
	next(23, "", findHandle(t, next(23, "/search Studio 8", ""), "Studio 8"))
	projects[7].Revision++
	assertText(t, next(23, "/last", ""), "недоступ")
	next(23, "", findHandle(t, next(23, "/search Studio 8", ""), "Studio 8"))
	assertText(t, next(23, "/last", ""), "пока нет сохранённой ссылки")
	projects[7].Mask = telegrammanage.PermitMetricsRead
	assertText(t, next(23, "/last", ""), "нет доступа")
	if len(f.invoice) != 1 || len(f.recovered) != 2 {
		t.Fatal("actor, epoch, grant revision or permission fence allowed recovery")
	}

	list = next(23, "/projects", "")
	card = next(23, "", findHandle(t, list, "Studio 1"))
	orders := findHandle(t, card, "Заказы")
	f.grants[23] = projects[1:]
	assertText(t, next(23, "", orders), "недоступ")
	if f.orderCalls != 0 {
		t.Fatal("revoked orders permission was used")
	}
}

const checkoutURLText = "https://checkout.example.invalid/"

func fixtureUpdate(id, user int64, input, handle string) []byte {
	return fixtureUpdateInLanguage(id, user, input, handle, "ru")
}

func fixtureUpdateInLanguage(id, user int64, input, handle, hint string) []byte {
	sender := map[string]any{"id": user, "is_bot": false}
	if hint != "" {
		sender["language_code"] = hint
	}
	chat := map[string]any{"id": user, "type": "private"}
	message := map[string]any{"date": 1700000000, "message_id": id, "chat": chat}
	data := map[string]any{"update_id": id}
	if handle == "" {
		message["from"], message["text"] = sender, input
		data["message"] = message
	} else {
		message["from"], message["text"] = map[string]any{"id": 4, "is_bot": true}, "Huetix"
		data["callback_query"] = map[string]any{
			"id": fmt.Sprint(id), "from": sender, "message": message, "chat_instance": "23", "data": handle,
		}
	}
	raw, _ := json.Marshal(data)
	return raw
}

func assertText(t *testing.T, calls []Call, needle string) {
	t.Helper()
	for _, c := range calls {
		var body struct {
			Text string
			Rich struct{ HTML string } `json:"rich_message"`
		}
		if json.Unmarshal(c.Payload, &body) == nil && (strings.Contains(body.Text, needle) || strings.Contains(body.Rich.HTML, needle)) {
			return
		}
	}
	t.Fatalf("reply containing %q missing, calls were %+v", needle, calls)
}

func findHandle(t *testing.T, calls []Call, label string) string {
	t.Helper()
	for _, call := range calls {
		var wire struct {
			ReplyMarkup struct {
				Keyboard [][]wireButton `json:"inline_keyboard"`
			} `json:"reply_markup"`
		}
		if json.Unmarshal(call.Payload, &wire) != nil {
			continue
		}
		for _, row := range wire.ReplyMarkup.Keyboard {
			for _, b := range row {
				if strings.Contains(b.Text, label) {
					return b.Data
				}
			}
		}
	}
	t.Fatalf("button %q missing", label)
	return ""
}
