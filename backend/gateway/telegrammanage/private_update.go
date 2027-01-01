package telegrammanage

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"unicode/utf8"
)

const (
	maxPrivateUpdateBytes  = 16 << 10
	maxPrivateObjectFields = 64
)

var ErrInvalidPrivateUpdate = errors.New("telegram_private_update_rejected")

type PrivateCommand string

const (
	CommandStart PrivateCommand = "/start"
	CommandMenu  PrivateCommand = "/menu"
	CommandOwnID PrivateCommand = "/id"
)

// ParsedPrivateUpdate is an untrusted shape projection, not a policy Request.
// It contains no authentication flag, bot epoch, project, grant or action.
type ParsedPrivateUpdate struct {
	UpdateID        int64
	User            UserID
	ChatID          int64
	MessageID       int64
	Context         UpdateContext
	Command         PrivateCommand
	CallbackQueryID string
	CallbackHandle  string
}

// ParsePrivateUpdate accepts only the plain v1 private interaction shape. The
// receiver must independently authenticate the ingress and resolve the current
// registered bot; expectedBot is not read from the JSON. A successful parse
// alone does not attest Telegram as the sender or authorize any command.
// Callbacks require a separate opaque-intent lookup and fresh project policy.
// Failure says nothing about whether the transport should retry or acknowledge.
func ParsePrivateUpdate(raw []byte, expectedBot BotID) (ParsedPrivateUpdate, error) {
	if !validTelegramID(int64(expectedBot)) || len(raw) == 0 ||
		len(raw) > maxPrivateUpdateBytes || !utf8.Valid(raw) {
		return ParsedPrivateUpdate{}, ErrInvalidPrivateUpdate
	}
	obj, ok := privateUpdateObject(raw)
	if !ok || len(obj) != 2 {
		return ParsedPrivateUpdate{}, ErrInvalidPrivateUpdate
	}
	id, ok := privateUpdateID(obj["update_id"])
	if !ok {
		return ParsedPrivateUpdate{}, ErrInvalidPrivateUpdate
	}
	var parsed ParsedPrivateUpdate
	switch {
	case obj["message"] != nil:
		parsed, ok = parsePrivateCommand(obj["message"], expectedBot)
	case obj["callback_query"] != nil:
		parsed, ok = parsePrivateCallback(obj["callback_query"], expectedBot)
	default:
		ok = false
	}
	if !ok {
		return ParsedPrivateUpdate{}, ErrInvalidPrivateUpdate
	}
	parsed.UpdateID = id
	return parsed, nil
}

func parsePrivateCommand(raw json.RawMessage, expectedBot BotID) (ParsedPrivateUpdate, bool) {
	msg, ok := privateUpdateObject(raw)
	if !ok || !privateMessageFields(msg, false) {
		return ParsedPrivateUpdate{}, false
	}
	chat, message, ok := privateMessageIDs(msg)
	user, human := privateUserID(msg["from"], false)
	if !ok || !human || user != chat || user == int64(expectedBot) {
		return ParsedPrivateUpdate{}, false
	}
	text, ok := privateUpdateString(msg["text"])
	command := PrivateCommand(text)
	switch command {
	case CommandStart, CommandMenu, CommandOwnID:
	default:
		return ParsedPrivateUpdate{}, false
	}
	if !ok || !privateCommandEntity(msg["entities"], len(text)) {
		return ParsedPrivateUpdate{}, false
	}
	return ParsedPrivateUpdate{
		User: UserID(user), ChatID: chat, MessageID: message,
		Context: PrivateUserMessage, Command: command,
	}, true
}

func parsePrivateCallback(raw json.RawMessage, expectedBot BotID) (ParsedPrivateUpdate, bool) {
	callback, ok := privateUpdateObject(raw)
	if !ok || len(callback) != 5 {
		return ParsedPrivateUpdate{}, false
	}
	// Exactly id, from, message, chat_instance and data are required below.
	// An inline_message_id, game_short_name or unknown sixth field cannot qualify.
	queryID, ok := privateOpaqueASCII(callback["id"], 128, false)
	handle, handleOK := privateOpaqueASCII(callback["data"], 64, true)
	_, instanceOK := privateOpaqueASCII(callback["chat_instance"], 128, false)
	user, human := privateUserID(callback["from"], false)
	msg, msgOK := privateUpdateObject(callback["message"])
	if !ok || !handleOK || !instanceOK || !human || !msgOK || !privateMessageFields(msg, true) {
		return ParsedPrivateUpdate{}, false
	}
	chat, message, ok := privateMessageIDs(msg)
	bot, sentByBot := privateUserID(msg["from"], true)
	text, hasText := privateUpdateString(msg["text"])
	if !ok || !sentByBot || !hasText || len(text) == 0 || user != chat ||
		user == int64(expectedBot) || bot != int64(expectedBot) {
		return ParsedPrivateUpdate{}, false
	}
	return ParsedPrivateUpdate{
		User: UserID(user), ChatID: chat, MessageID: message, Context: PrivateUserCallback,
		CallbackQueryID: queryID, CallbackHandle: handle,
	}, true
}

func privateMessageFields(msg map[string]json.RawMessage, callback bool) bool {
	for key := range msg {
		switch key {
		case "message_id", "date", "chat", "from", "text", "entities":
			// Accepted only for ordinary plain messages, never raw subject activity.
		case "edit_date", "reply_markup", "link_preview_options", "has_protected_content":
			// Harmless context attached to a bot's own menu message; not used
			// as evidence of the action or callback handle.
			if !callback {
				return false
			}
		default:
			// Deny forwarded, anonymous, business, via-bot, topic, media,
			// linked-channel and every unknown Message context by default.
			return false
		}
	}
	return true
}

func privateMessageIDs(msg map[string]json.RawMessage) (chatID, messageID int64, ok bool) {
	// MaybeInaccessibleMessage has date=0; never accept it as a menu source.
	if _, ok := privateUpdateID(msg["date"]); !ok {
		return 0, 0, false
	}
	messageID, ok = privateUpdateID(msg["message_id"])
	if !ok {
		return 0, 0, false
	}
	chat, ok := privateUpdateObject(msg["chat"])
	if !ok || chat["is_forum"] != nil || chat["is_direct_messages"] != nil {
		return 0, 0, false
	}
	kind, ok := privateUpdateString(chat["type"])
	if !ok || kind != "private" {
		return 0, 0, false
	}
	chatID, ok = privateUpdateID(chat["id"])
	if !ok {
		return 0, 0, false
	}
	return chatID, messageID, true
}

func privateUserID(raw json.RawMessage, isBot bool) (int64, bool) {
	user, ok := privateUpdateObject(raw)
	if !ok || string(user["is_bot"]) != strconv.FormatBool(isBot) {
		return 0, false
	}
	return privateUpdateID(user["id"])
}

func privateCommandEntity(raw json.RawMessage, commandBytes int) bool {
	// Some clients provide only the exact ASCII command text. If Telegram
	// includes entities, require one bot_command covering the whole text
	// (ASCII bytes = UTF-16 units for these commands).
	if raw == nil {
		return true
	}
	var entities []json.RawMessage
	if json.Unmarshal(raw, &entities) != nil || len(entities) != 1 {
		return false
	}
	entity, ok := privateUpdateObject(entities[0])
	if !ok || len(entity) != 3 || string(entity["offset"]) != "0" {
		return false
	}
	kind, ok := privateUpdateString(entity["type"])
	length, lengthOK := privateUpdateID(entity["length"])
	return ok && kind == "bot_command" && lengthOK && length == int64(commandBytes)
}

func privateUpdateObject(raw []byte) (map[string]json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		if len(fields) >= maxPrivateObjectFields {
			return nil, false
		}
		token, err := dec.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, false
		}
		if _, dup := fields[key]; dup {
			return nil, false
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, false
		}
		fields[key] = value
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return fields, true
}

func privateUpdateID(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 || len(raw) > 16 || raw[0] < '1' || raw[0] > '9' {
		return 0, false
	}
	for _, b := range raw[1:] {
		if b < '0' || b > '9' {
			return 0, false
		}
	}
	id, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil || !validTelegramID(id) {
		return 0, false
	}
	return id, true
}

func privateUpdateString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var value string
	err := json.Unmarshal(raw, &value)
	return value, err == nil
}

func privateOpaqueASCII(raw json.RawMessage, max int, urlSafe bool) (string, bool) {
	s, ok := privateUpdateString(raw)
	if !ok || len(s) == 0 || len(s) > max {
		return "", false
	}
	for i := range len(s) {
		b := s[i]
		if b < 0x21 || b > 0x7e ||
			(urlSafe && !(b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' ||
				b >= '0' && b <= '9' || b == '_' || b == '-')) {
			return "", false
		}
	}
	return s, true
}
