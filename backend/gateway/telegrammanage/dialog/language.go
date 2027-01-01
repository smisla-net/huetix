package dialog

import (
	"encoding/json"
	"strings"
)

type language string

const (
	english language = "en"
	russian language = "ru"
	chinese language = "zh-CN"
)

func (l language) supported() bool {
	return l == english || l == russian || l == chinese
}

// Telegram supplies an optional language tag. Only its supported primary
// language enters the normalized update; no profile fields are retained.
func telegramLanguage(raw json.RawMessage) language {
	sender, ok := object(raw)
	if !ok {
		return ""
	}
	var code string
	if json.Unmarshal(sender["language_code"], &code) != nil || len(code) > 35 {
		return ""
	}
	tags := strings.Split(strings.ToLower(code), "-")
	for _, tag := range tags {
		if len(tag) == 0 || len(tag) > 8 {
			return ""
		}
		for _, c := range tag {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
				return ""
			}
		}
	}
	switch tags[0] {
	case "en":
		return english
	case "ru":
		return russian
	case "zh":
		return chinese
	default:
		return ""
	}
}

func preferredLanguage(preference, hint language) language {
	if preference.supported() {
		return preference
	}
	if hint.supported() {
		return hint
	}
	return english
}

// The session already owns transient prompt state. A tagged value stores the
// override beside that prompt while still accepting the older plain values.
// Auto needs no override and uses the original representation.
const languageStatePrefix = "locale-v1:"

func packSessionPrompt(prompt string, preference language) string {
	if preference.supported() {
		return languageStatePrefix + string(preference) + ":" + prompt
	}
	return prompt
}

func unpackSessionPrompt(state string) (string, language) {
	encoded, versioned := strings.CutPrefix(state, languageStatePrefix)
	if !versioned {
		return state, ""
	}
	code, prompt, ok := strings.Cut(encoded, ":")
	preference := language(code)
	if !ok || !preference.supported() {
		return "", ""
	}
	switch prompt {
	case "", projectSearch, orderSearch, invoiceAmount:
		return prompt, preference
	default:
		return "", preference
	}
}

func (l language) menuButton() button {
	return button{l.text("language"), intent{View: "language"}}
}

func (l language) languageMenu(preference language, saved bool) screen {
	option := func(name string, choice language) button {
		if choice == preference {
			name = "✓ " + name
		}
		return button{name, intent{View: "set_language", Language: choice}}
	}
	text := l.text("languagePrompt")
	if saved {
		text = l.text("languageSaved")
	}
	return screen{
		text: text,
		rows: [][]button{
			{option("English", english), option("Русский", russian), option("简体中文", chinese)},
			{option(l.text("languageAuto"), ""), l.homeButton()},
		},
	}
}
