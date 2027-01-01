package dialog

// One visual accent per screen. Selection, navigation and filters remain
// neutral, except for the active period and the main search action.
func (s screen) style(row int, i intent) string {
	switch {
	case i.View == "invoice_confirm":
		return "success"
	case i.View == "metrics" && s.period > 0 && row == 0 && i.Days == s.period:
		return "primary"
	case i.View == s.primary && i.View != "":
		return "primary"
	}
	return ""
}

// Keep the complete fallback keyboard identical so a server rejecting the
// new Rich API can never change the meaning of an action.
func (s screen) card(chatID, messageID int64, keys [][]wireButton) Call {
	plain := messageCall(chatID, messageID, s.text, keys)
	if s.rich == "" || s.paymentURL != "" {
		return plain
	}
	method := "sendRichMessage"
	payload := map[string]any{"chat_id": chatID, "rich_message": map[string]string{"html": s.rich}}
	if messageID != 0 {
		method = "editMessageText"
		payload["message_id"] = messageID
	} else {
		payload["protect_content"] = true
	}
	if len(keys) > 0 {
		payload["reply_markup"] = map[string]any{"inline_keyboard": keys}
	}
	rich := wireCall(method, payload)
	rich.Fallback = &plain
	return rich
}
