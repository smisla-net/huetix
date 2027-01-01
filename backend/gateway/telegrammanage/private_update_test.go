package telegrammanage

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

const (
	testPrivateActorID    UserID = 1099511627797
	testPrivateReceiverID BotID  = 1099511627826
)

const validPrivateCommandUpdate = `{
	"update_id":600001,
	"message":{
		"message_id":7,"date":1700000000,
		"from":{"id":1099511627797,"is_bot":false,"first_name":"Synthetic"},
		"chat":{"id":1099511627797,"type":"private"},
		"text":"/start","entities":[{"offset":0,"length":6,"type":"bot_command"}]
	}
}`

const validPrivateCallbackUpdate = `{
	"update_id":600002,
	"callback_query":{
		"id":"4321","chat_instance":"-123","data":"test_opaque-key",
		"from":{"id":1099511627797,"is_bot":false},
		"message":{
			"message_id":8,"date":1700000000,"edit_date":1700000020,
			"from":{"id":1099511627826,"is_bot":true},
			"chat":{"id":1099511627797,"type":"private"},
			"text":"Synthetic menu",
			"reply_markup":{"inline_keyboard":[[{"text":"Orders","callback_data":"test_opaque-key"}]]}
		}
	}
}`

func TestParsePrivateUpdateCommandAndCallback(t *testing.T) {
	command := func(text string, size int) string {
		body := strings.Replace(validPrivateCommandUpdate, "/start", text, 1)
		return strings.Replace(body, `"length":6`, fmt.Sprintf(`"length":%d`, size), 1)
	}
	for _, tc := range []struct {
		raw  string
		want ParsedPrivateUpdate
	}{
		{validPrivateCommandUpdate, ParsedPrivateUpdate{
			UpdateID: 600001, User: testPrivateActorID, ChatID: int64(testPrivateActorID),
			MessageID: 7, Context: PrivateUserMessage, Command: CommandStart,
		}},
		{command("/menu", 5), ParsedPrivateUpdate{
			UpdateID: 600001, User: testPrivateActorID, ChatID: int64(testPrivateActorID),
			MessageID: 7, Context: PrivateUserMessage, Command: CommandMenu,
		}},
		{command("/id", 3), ParsedPrivateUpdate{
			UpdateID: 600001, User: testPrivateActorID, ChatID: int64(testPrivateActorID),
			MessageID: 7, Context: PrivateUserMessage, Command: CommandOwnID,
		}},
		{validPrivateCallbackUpdate, ParsedPrivateUpdate{
			UpdateID: 600002, User: testPrivateActorID, ChatID: int64(testPrivateActorID),
			MessageID: 8, Context: PrivateUserCallback, CallbackQueryID: "4321", CallbackHandle: "test_opaque-key",
		}},
	} {
		got, err := ParsePrivateUpdate([]byte(tc.raw), testPrivateReceiverID)
		if err != nil || got != tc.want {
			t.Fatalf("got %+v (%v), want %+v", got, err, tc.want)
		}
	}

	withoutEntities := strings.Replace(validPrivateCommandUpdate,
		`,"entities":[{"offset":0,"length":6,"type":"bot_command"}]`, "", 1)
	got, err := ParsePrivateUpdate([]byte(withoutEntities), testPrivateReceiverID)
	if err != nil || got.Command != CommandStart {
		t.Fatalf("exact text with absent optional entities: %+v %v", got, err)
	}
	spaced := strings.ReplaceAll(validPrivateCommandUpdate, ":", " : ")
	got, err = ParsePrivateUpdate([]byte(spaced), testPrivateReceiverID)
	if err != nil || got.Command != CommandStart {
		t.Fatalf("legal JSON whitespace changed result: %+v %v", got, err)
	}
}

func TestParsePrivateUpdateDoesNotAuthenticatePolicy(t *testing.T) {
	got, err := ParsePrivateUpdate([]byte(validPrivateCommandUpdate), testPrivateReceiverID)
	if err != nil {
		t.Fatal(err)
	}
	req, cur := fixture()
	req.User, req.Context, req.Authenticated = got.User, got.Context, false
	if Allows(req, cur) {
		t.Fatal("valid JSON shape became proof of authenticated ingress")
	}
}

func TestParsePrivateUpdateRejectsForeignAndUnsupportedContexts(t *testing.T) {
	cmd, cb := validPrivateCommandUpdate, validPrivateCallbackUpdate
	type testCase struct {
		name string
		body string
		bot  BotID
	}
	tcs := []testCase{
		{"missing receiver", cmd, 0},
		{"own bot as actor", cmd, BotID(testPrivateActorID)},
		{"different receiver authored callback", cb, testPrivateReceiverID + 1},
		{"wrong authored bot", strings.Replace(cb, "1099511627826", "1099511627827", 1), testPrivateReceiverID},
		{"human authored callback message", strings.Replace(cb, `"is_bot":true`, `"is_bot":false`, 1), testPrivateReceiverID},
		{"bot actor callback", strings.Replace(cb, `"is_bot":false`, `"is_bot":true`, 1), testPrivateReceiverID},
		{"different user chat", strings.Replace(cb, `"chat":{"id":1099511627797`, `"chat":{"id":1099511627798`, 1), testPrivateReceiverID},
		{"missing callback message", `{"update_id":9,"callback_query":{"id":"4","chat_instance":"9","from":{"id":12,"is_bot":false},"data":"x"}}`, testPrivateReceiverID},
		{"inaccessible callback message", strings.Replace(cb, `"date":1700000000`, `"date":0`, 1), testPrivateReceiverID},
		{"unknown update kind", strings.Replace(cmd, `"message":`, `"future_message":`, 1), testPrivateReceiverID},
		{"edited command", strings.Replace(cmd, `"message":`, `"edited_message":`, 1), testPrivateReceiverID},
		{"channel post", strings.Replace(cmd, `"message":`, `"channel_post":`, 1), testPrivateReceiverID},
		{"inline query", strings.Replace(cmd, `"message":`, `"inline_query":`, 1), testPrivateReceiverID},
		{"business update", strings.Replace(cmd, `"message":`, `"business_message":`, 1), testPrivateReceiverID},
		{"multiple variants", strings.Replace(cmd, `"update_id":600001`, `"update_id":600001,"edited_message":{}`, 1), testPrivateReceiverID},
		{"inline callback without message", strings.Replace(cb, `"message":`, `"inline_message_id":`, 1), testPrivateReceiverID},
		{"inline callback with message", strings.Replace(cb, `"id":"4321"`, `"id":"4321","inline_message_id":"x"`, 1), testPrivateReceiverID},
		{"game callback", strings.Replace(cb, `"data":`, `"game_short_name":`, 1), testPrivateReceiverID},
		{"caption not text", strings.Replace(cmd, `"text":`, `"caption":`, 1), testPrivateReceiverID},
	}
	for _, kind := range []string{"group", "supergroup", "channel", "sender"} {
		tcs = append(tcs, testCase{
			"chat " + kind, strings.Replace(cmd, `"type":"private"`, `"type":"`+kind+`"`, 1), testPrivateReceiverID,
		})
	}
	for _, field := range []string{
		"forward_origin", "forward_from", "forward_from_chat", "forward_sender_name",
		"is_automatic_forward", "sender_chat", "via_bot", "business_connection_id",
		"sender_business_bot", "guest_query_id", "message_thread_id", "is_topic_message",
		"direct_messages_topic", "photo", "sticker", "future_context",
	} {
		for _, raw := range []string{cmd, cb} {
			injected := strings.Replace(raw, `"message_id":`, `"`+field+`":null,"message_id":`, 1)
			tcs = append(tcs, testCase{"message field " + field, injected, testPrivateReceiverID})
		}
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			assertPrivateUpdateRejected(t, []byte(tc.body), tc.bot)
		})
	}
}

func TestParsePrivateUpdateRejectsBadIDsAndJSON(t *testing.T) {
	cmd, cb := validPrivateCommandUpdate, validPrivateCallbackUpdate
	for _, id := range []string{`"1"`, `0`, `-1`, `1.0`, `1e0`, `01`, `null`, `true`, `4503599627370496`, `18446744073709551616`} {
		t.Run(id, func(t *testing.T) {
			for _, changes := range [][2]string{
				{`"update_id":600001`, `"update_id":` + id},
				{`"message_id":7`, `"message_id":` + id},
				{`"id":1099511627797,"is_bot"`, `"id":` + id + `,"is_bot"`},
				{`"id":1099511627797,"type"`, `"id":` + id + `,"type"`},
			} {
				assertPrivateUpdateRejected(t, []byte(strings.Replace(cmd, changes[0], changes[1], 1)), testPrivateReceiverID)
			}
		})
	}
	for _, body := range []string{
		"", "[]", "null", cmd + " {}", cmd + " trailing", cmd[:len(cmd)-1],
		strings.Repeat(" ", maxPrivateUpdateBytes) + cmd,
		strings.Replace(cmd, "Synthetic", "\xff", 1),
		strings.Replace(cmd, `"update_id":600001`, `"update_id":600001,"update_id":600002`, 1),
		strings.Replace(cmd, `"id":1099511627797`, `"id":1,"\u0069d":1099511627797`, 1),
		strings.Replace(cmd, `"is_bot":false`, `"is_bot":"false"`, 1),
		strings.Replace(cmd, `"is_bot":false,`, "", 1),
		strings.Replace(cmd, `"type":"private"`, `"type":"private","type":"private"`, 1),
		strings.Replace(cb, `"data":"test_opaque-key"`, `"data":"test_opaque-key","data":"other"`, 1),
	} {
		assertPrivateUpdateRejected(t, []byte(body), testPrivateReceiverID)
	}
	var extra strings.Builder
	for i := range maxPrivateObjectFields {
		fmt.Fprintf(&extra, `"extra_%d":null,`, i)
	}
	many := strings.Replace(cmd, `"first_name":"Synthetic"`, extra.String()+`"first_name":"Synthetic"`, 1)
	assertPrivateUpdateRejected(t, []byte(many), testPrivateReceiverID)
	max := strings.Replace(cmd, "600001", "4503599627370495", 1)
	got, err := ParsePrivateUpdate([]byte(max), testPrivateReceiverID)
	if err != nil || got.UpdateID != 4503599627370495 {
		t.Fatalf("highest supported exact ID was lost: %+v %v", got, err)
	}
}

func TestParsePrivateUpdateCommandAndOpaqueHandleBounds(t *testing.T) {
	cmd, cb := validPrivateCommandUpdate, validPrivateCallbackUpdate
	for _, text := range []string{"/orders", "/stats", "/new", "/start@otherbot", "/START", "/start code", "/start ", " /start", "/start\n"} {
		t.Run(text, func(t *testing.T) {
			body := strings.Replace(cmd, `"/start"`, fmt.Sprintf("%q", text), 1)
			assertPrivateUpdateRejected(t, []byte(body), testPrivateReceiverID)
		})
	}
	for _, entity := range []string{
		`{"offset":1,"length":6,"type":"bot_command"}`,
		`{"offset":0,"length":5,"type":"bot_command"}`,
		`{"offset":0,"length":6,"type":"mention"}`,
		`{"offset":0,"length":6,"type":"bot_command","type":"bot_command"}`,
	} {
		body := strings.Replace(cmd, `{"offset":0,"length":6,"type":"bot_command"}`, entity, 1)
		assertPrivateUpdateRejected(t, []byte(body), testPrivateReceiverID)
	}
	for _, handle := range []string{"", "x:y", "x y", "\n", "я", strings.Repeat("a", 65)} {
		body := strings.Replace(cb, `"data":"test_opaque-key"`, `"data":`+fmt.Sprintf("%q", handle), 1)
		assertPrivateUpdateRejected(t, []byte(body), testPrivateReceiverID)
	}
	handle := strings.Repeat("a", 64)
	body := strings.Replace(cb, `"data":"test_opaque-key"`, `"data":"`+handle+`"`, 1)
	got, err := ParsePrivateUpdate([]byte(body), testPrivateReceiverID)
	if err != nil || got.CallbackHandle != handle {
		t.Fatalf("opaque boundary handle changed: %+v %v", got, err)
	}
	// The legitimate pointer is looked up on the server, not in echoed
	// message markup. Telegram explicitly does not guarantee it is present there.
	fmtBody := strings.Replace(body, `"callback_data":"test_opaque-key"`, `"callback_data":"another-handle"`, 1)
	got, err = ParsePrivateUpdate([]byte(fmtBody), testPrivateReceiverID)
	if err != nil || got.CallbackHandle != handle {
		t.Fatalf("echoed markup replaced callback handle: %+v %v", got, err)
	}
}

func assertPrivateUpdateRejected(t *testing.T, raw []byte, bot BotID) {
	t.Helper()
	got, err := ParsePrivateUpdate(raw, bot)
	if got != (ParsedPrivateUpdate{}) || !errors.Is(err, ErrInvalidPrivateUpdate) {
		t.Fatalf("expected neutral rejection, got %+v (%v)", got, err)
	}
}
