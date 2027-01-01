package dialog

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/telegrammanage"
)

const deepLinkParameter = "huetix"

type update struct {
	telegrammanage.ParsedPrivateUpdate
	text          string
	inlineID      string
	inlinePrivate bool
	query         *inlineSearch
	selection     string
	locale        language
}

// ValidUpdate distinguishes an eligible interaction from an ignored update.
// Eligibility only concerns shape. The receiver authenticates the bot and
// records deduplication before dispatching.
func ValidUpdate(raw []byte, botID int64) bool {
	_, ok := parseUpdate(raw, botID)
	return ok
}

// MinimalUpdate removes profile fields, location and non-bot-chat search text.
// Recognized private search terms are encrypted until dispatch. It retains only the fields required
// to dispatch an already validated update. The receiver still authenticates
// the transport and fences the bot epoch before accepting the result.
func MinimalUpdate(raw []byte, botID int64) ([]byte, bool) {
	u, ok := parseUpdate(raw, botID)
	if !ok {
		return nil, false
	}
	payload := map[string]any{"update_id": u.UpdateID}
	sender := map[string]any{"id": int64(u.User), "is_bot": false}
	if u.locale != "" {
		sender["language_code"] = string(u.locale)
	}
	if u.inlineID != "" {
		q := map[string]any{"id": u.inlineID, "from": sender}
		if u.inlinePrivate {
			q["chat_type"] = "sender"
		}
		if u.query != nil {
			q["query"], q["offset"] = u.query.raw, u.query.offset
		}
		payload["inline_query"] = q
	} else {
		message := map[string]any{
			"date": 1, "message_id": u.MessageID, "chat": map[string]any{"id": u.ChatID, "type": "private"},
		}
		if u.CallbackQueryID != "" {
			message["text"] = "Huetix"
			message["from"] = map[string]any{"id": botID, "is_bot": true}
			payload["callback_query"] = map[string]any{
				"id": u.CallbackQueryID, "from": sender, "message": message,
				"chat_instance": "private", "data": u.CallbackHandle,
			}
		} else {
			text := u.text
			if u.Command != "" {
				text = string(u.Command)
				if u.text != "" {
					text += " " + u.text
				}
			}
			message["text"], message["from"] = text, sender
			if u.selection != "" {
				message["via_bot"] = map[string]any{"id": botID, "is_bot": true}
			}
			payload["message"] = message
		}
	}
	normalized, err := json.Marshal(payload)
	return normalized, err == nil
}

func parseUpdate(raw []byte, botID int64) (update, bool) {
	if !validID(botID) || len(raw) == 0 || len(raw) > 16<<10 || !utf8.Valid(raw) {
		return update{}, false
	}
	obj, ok := object(raw)
	if !ok || len(obj) != 2 {
		return update{}, false
	}
	if obj["inline_query"] != nil {
		return parseInline(obj, botID)
	}
	if obj["callback_query"] != nil {
		// Rich messages carry blocks in place of the legacy text field. Nothing
		// inside those blocks is evidence of the callback's author or intent.
		cb, ok := object(obj["callback_query"])
		if !ok {
			return update{}, false
		}
		msg, ok := object(cb["message"])
		if !ok {
			return update{}, false
		}
		if rich, exists := msg["rich_message"]; exists {
			data, ok := object(rich)
			var blocks []json.RawMessage
			if !ok || json.Unmarshal(data["blocks"], &blocks) != nil || len(blocks) == 0 {
				return update{}, false
			}
			msg["text"] = json.RawMessage(`"Huetix"`)
			delete(msg, "rich_message")
			cb["message"], _ = json.Marshal(msg)
			obj["callback_query"], _ = json.Marshal(cb)
			raw, _ = json.Marshal(obj)
		}
		p, err := telegrammanage.ParsePrivateUpdate(raw, telegrammanage.BotID(botID))
		if err != nil || len(p.CallbackHandle) != 24 || !strings.HasPrefix(p.CallbackHandle, "d_") {
			return update{}, false
		}
		return update{ParsedPrivateUpdate: p, locale: telegramLanguage(cb["from"])}, true
	}
	return parseMessage(obj, botID)
}

func parseMessage(obj map[string]json.RawMessage, botID int64) (update, bool) {
	msg, ok := object(obj["message"])
	var text string
	if !ok || json.Unmarshal(msg["text"], &text) != nil || text == "" || utf8.RuneCountInString(text) > 128 {
		return update{}, false
	}
	for _, r := range text {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return update{}, false
		}
	}
	command, args, _ := strings.Cut(text, " ")
	if !strings.HasPrefix(command, "/") {
		command, args = "", text
	}
	args = strings.TrimSpace(args)
	if command == "" && args == "" {
		return update{}, false
	}
	var selection string
	switch command {
	case "/start":
		if args != "" && args != deepLinkParameter {
			return update{}, false
		}
	case "/orders", "/search", "":
	case "/menu", "/id", "/help", "/projects", "/metrics", "/last", "/language":
		if args != "" {
			return update{}, false
		}
	default:
		via, ok := object(msg["via_bot"])
		var id int64
		if !ok || text != command || !selectionCommand.MatchString(command) || string(via["is_bot"]) != "true" || json.Unmarshal(via["id"], &id) != nil || id != botID {
			return update{}, false
		}
		delete(msg, "via_bot")
		selection = strings.TrimPrefix(command, "/")
	}
	if command != "" && !commandEntity(msg["entities"], len(command)) {
		return update{}, false
	}

	// Validate the surrounding message and sender with the strict v1 parser.
	// The command grammar above is the only part replaced by this package.
	msg["text"] = json.RawMessage(`"/menu"`)
	delete(msg, "entities")
	obj["message"], _ = json.Marshal(msg)
	normalized, _ := json.Marshal(obj)
	p, err := telegrammanage.ParsePrivateUpdate(normalized, telegrammanage.BotID(botID))
	if err != nil {
		return update{}, false
	}
	p.Command = telegrammanage.PrivateCommand(command)
	return update{ParsedPrivateUpdate: p, text: args, selection: selection, locale: telegramLanguage(msg["from"])}, true
}

func commandEntity(raw json.RawMessage, length int) bool {
	if raw == nil {
		return true
	}
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil || len(list) != 1 {
		return false
	}
	fields, ok := object(list[0])
	var kind string
	var offset, size int
	return ok && len(fields) == 3 &&
		json.Unmarshal(fields["type"], &kind) == nil && kind == "bot_command" &&
		string(fields["offset"]) != "null" && json.Unmarshal(fields["offset"], &offset) == nil && offset == 0 &&
		json.Unmarshal(fields["length"], &size) == nil && size == length
}

func parseInline(obj map[string]json.RawMessage, botID int64) (update, bool) {
	var updateID int64
	if json.Unmarshal(obj["update_id"], &updateID) != nil || !validID(updateID) {
		return update{}, false
	}
	query, ok := object(obj["inline_query"])
	if !ok {
		return update{}, false
	}
	for key := range query {
		switch key {
		case "id", "from", "query", "offset", "chat_type", "location":
		default:
			return update{}, false
		}
	}
	sender, ok := object(query["from"])
	var userID int64
	if !ok || string(sender["is_bot"]) != "false" ||
		json.Unmarshal(sender["id"], &userID) != nil || !validID(userID) || userID == botID {
		return update{}, false
	}
	var id string
	if json.Unmarshal(query["id"], &id) != nil || len(id) == 0 || len(id) > 128 {
		return update{}, false
	}
	for i := range len(id) {
		if id[i] < 0x21 || id[i] > 0x7e {
			return update{}, false
		}
	}
	return update{ParsedPrivateUpdate: telegrammanage.ParsedPrivateUpdate{UpdateID: updateID, User: telegrammanage.UserID(userID)}, inlineID: id, inlinePrivate: string(query["chat_type"]) == `"sender"` && query["location"] == nil,
		query: parseSearch(query), locale: telegramLanguage(query["from"])}, true
}

func validID(id int64) bool {
	return id > 0 && id < 1<<52
}

func object(raw []byte) (map[string]json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok || len(fields) == 64 || fields[key] != nil {
			return nil, false
		}
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return nil, false
		}
		fields[key] = value
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return nil, false
	}
	_, err := dec.Token()
	return fields, err == io.EOF
}
