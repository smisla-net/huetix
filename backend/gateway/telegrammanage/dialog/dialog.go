package dialog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/smisla-net/huetix/backend/gateway/telegrammanage"
)

const (
	knownPermissions = telegrammanage.PermitOrdersRead | telegrammanage.PermitMetricsRead | telegrammanage.PermitInvoiceCreate

	projectSearch = "project_search"
	orderSearch   = "order_search"
	invoiceAmount = "invoice_amount"
	invoiceLast   = "invoice_last"
)

var projectID = regexp.MustCompile(`^prj_[0-9a-f]{32}$`)

// Respond plans replies in the durable inbox transaction for an authenticated,
// current receiver. The caller serializes updates per bot and sends calls only
// after commit. Project projections are read-only. Issuance is independently
// checked and idempotent at its owning transaction.
func Respond(ctx context.Context, tx *sql.Tx, directory Directory, botID, epoch int64, raw []byte) ([]Call, error) {
	u, ok := parseUpdate(raw, botID)
	if !ok {
		return nil, nil
	}
	if epoch <= 0 {
		return nil, errors.New("telegram_dialog_missing_epoch")
	}
	if u.inlineID != "" && (!u.inlinePrivate || tx == nil || directory == nil) {
		return []Call{inlineReply(u.locale, u.inlineID)}, nil
	}
	if tx == nil || directory == nil {
		return nil, errors.New("telegram_dialog_missing_dependencies")
	}
	d := dialog{tx: tx, directory: directory, botID: botID, epoch: epoch, update: u, locale: u.locale}
	if u.inlineID != "" {
		return d.search(ctx)
	}
	return d.respond(ctx)
}

func (d dialog) respond(ctx context.Context) ([]Call, error) {
	u := d.update
	if u.Command == "/start" {
		if err := d.start(ctx); err != nil {
			return nil, err
		}
	}
	s, err := d.loadSession(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return d.beforeStart(), nil
	}
	if err != nil {
		return nil, err
	}
	d.locale = preferredLanguage(s.preference, u.locale)
	i := commandIntent(u, s)
	if u.selection != "" {
		i, err = d.selected(ctx, s)
		if errors.Is(err, sql.ErrNoRows) {
			return []Call{messageCall(u.ChatID, 0, d.locale.text("selectionStale"), nil)}, nil
		}
		if err != nil {
			return nil, err
		}
	}
	if u.CallbackQueryID != "" {
		i, err = d.loadButton(ctx)
		if errors.Is(err, sql.ErrNoRows) {
			return []Call{answerCallback(u.CallbackQueryID, d.locale.text("buttonStale"))}, nil
		}
		if err != nil {
			return nil, err
		}
	}
	if i.View == "" {
		return nil, nil
	}
	view, err := d.navigate(ctx, &s, i)
	if err != nil {
		return nil, err
	}
	if view.confirmedInvoice.id != "" {
		if err := d.rememberLink(ctx, s, view.confirmedInvoice); err != nil {
			return nil, err
		}
	}
	if err = d.saveSession(ctx, s); err != nil {
		return nil, err
	}
	view.locale = preferredLanguage(s.preference, u.locale)
	calls, err := d.render(ctx, view)
	if err == nil && u.selection != "" {
		calls = append(calls, wireCall("deleteMessage", map[string]int64{"chat_id": u.ChatID, "message_id": u.MessageID}))
	}
	return calls, err
}

func (d dialog) beforeStart() []Call {
	switch {
	case d.update.CallbackQueryID != "":
		return []Call{answerCallback(d.update.CallbackQueryID, d.locale.text("callbackStart"))}
	case d.update.Command == "/id":
		return []Call{messageCall(d.update.ChatID, 0, d.locale.ownID(d.update.User), d.locale.idScreen(d.update.User).linkKeyboard())}
	case d.update.Command != "":
		return []Call{messageCall(d.update.ChatID, 0, d.locale.text("welcomeStart"), nil)}
	default:
		return nil
	}
}

func commandIntent(u update, s session) intent {
	switch u.Command {
	case "/start":
		if u.text == deepLinkParameter {
			return intent{View: projectSearch}
		}
		return intent{View: "home"}
	case "/menu":
		return intent{View: "home"}
	case "/id":
		return intent{View: "id"}
	case "/help":
		return intent{View: "help"}
	case "/language":
		return intent{View: "language"}
	case "/projects":
		return intent{View: "projects"}
	case "/search":
		if u.text == "" {
			return intent{View: projectSearch}
		}
		return intent{View: "projects", Search: u.text}
	case "/last":
		return s.view(invoiceLast)
	case "/orders":
		i := s.view("orders")
		i.Search = u.text
		return i
	case "/metrics":
		i := s.view("metrics")
		i.Days = 7
		return i
	case "":
		switch s.prompt {
		case projectSearch:
			return intent{View: "projects", Search: u.text}
		case orderSearch:
			i := s.view("orders")
			i.Search = u.text
			return i
		case invoiceAmount:
			i := s.view("invoice_review")
			i.Amount = u.text
			return i
		}
	}
	return intent{}
}

func (d dialog) navigate(ctx context.Context, s *session, i intent) (screen, error) {
	s.prompt = ""
	switch i.View {
	case "language":
		return d.locale.languageMenu(s.preference, false), nil
	case "set_language":
		if i.Language != "" && !i.Language.supported() {
			return screen{}, errors.New("telegram_dialog_invalid_language")
		}
		s.preference = i.Language
		l := preferredLanguage(s.preference, d.update.locale)
		return l.languageMenu(s.preference, true), nil
	}
	preference := s.preference
	defer func() { s.preference = preference }()
	switch i.View {
	case "id":
		return d.locale.idScreen(d.update.User), nil
	case "help":
		return d.locale.helpScreen(), nil
	case projectSearch:
		*s = session{prompt: projectSearch}
		if inlineEnabled(d.directory) {
			return screen{text: d.locale.text("inlineProjectPrompt"), rows: [][]button{{{d.locale.text("findProject"), intent{View: projectSearch}}}, {d.locale.projectsButton(), d.locale.homeButton()}}}, nil
		}
		return screen{text: d.locale.text("projectPrompt"),
			rows: [][]button{{d.locale.projectsButton(), d.locale.homeButton()}}}, nil
	}

	projects, err := d.projects(ctx)
	if err != nil {
		return screen{}, err
	}
	if i.View == "home" || i.View == "projects" {
		recent, current := currentProject(projects, s.view("project"))
		*s = session{}
		switch {
		case i.View == "home" && len(projects) == 1 && d.update.Command == "/start":
			p := projects[0]
			*s = session{projectID: p.ID, revision: p.Revision}
			return d.projectOverview(ctx, p)
		case i.View == "home":
			if current {
				*s = session{projectID: recent.ID, revision: recent.Revision}
				return d.locale.welcome(projects, &recent), nil
			}
			return d.locale.welcome(projects, nil), nil
		default:
			return d.locale.projectList(projects, i), nil
		}
	}

	if i.ProjectID == "" {
		if len(projects) != 1 {
			return d.locale.unavailableScreen(d.locale.text("chooseProjectFirst")), nil
		}
		i.ProjectID, i.Revision = projects[0].ID, projects[0].Revision
	}
	p, ok := currentProject(projects, i)
	if !ok {
		*s = session{}
		return d.locale.unavailableScreen(d.locale.text("projectUnavailable")), nil
	}
	*s = session{projectID: p.ID, revision: p.Revision}
	switch i.View {
	case "project":
		return d.projectOverview(ctx, p)
	case "orders", "order", orderSearch:
		if p.Mask&telegrammanage.PermitOrdersRead != 0 {
			return d.ordersScreen(ctx, s, p, i)
		}
	case "metrics":
		if p.Mask&telegrammanage.PermitMetricsRead != 0 {
			return d.metricsScreen(ctx, p, i.Days)
		}
	case invoiceLast:
		if reader, ok := d.directory.(LinkReader); ok && p.Mask&telegrammanage.PermitInvoiceCreate != 0 {
			last, err := d.lastLink(ctx, p)
			if err != nil {
				return screen{}, err
			}
			return d.recoverLink(ctx, p, last, reader)
		}
	case invoiceAmount, "invoice_review", "invoice_confirm":
		if issue, ok := d.directory.(Issuer); ok && p.Mask&telegrammanage.PermitInvoiceCreate != 0 {
			return d.invoiceScreen(ctx, s, p, i, issue)
		}
	}
	return d.locale.unavailableScreen(d.locale.text("actionDenied")), nil
}

func (d dialog) projects(ctx context.Context) ([]Project, error) {
	projectRows, err := d.directory.Projects(ctx, d.tx, int64(d.update.User))
	if err != nil {
		return nil, err
	}
	projects := slices.Clone(projectRows)
	slices.SortFunc(projects, func(a, b Project) int {
		if byName := strings.Compare(strings.ToLower(label(a.Name, 48)), strings.ToLower(label(b.Name, 48))); byName != 0 {
			return byName
		}
		return strings.Compare(a.ID, b.ID)
	})
	seen := make(map[string]struct{}, len(projects))
	for _, p := range projects {
		if _, repeated := seen[p.ID]; repeated || !projectID.MatchString(p.ID) ||
			p.Revision <= 0 || p.Mask == 0 || p.Mask&^knownPermissions != 0 {
			return nil, errors.New("telegram_dialog_invalid_project_projection")
		}
		seen[p.ID] = struct{}{}
	}
	return projects, nil
}

func currentProject(projects []Project, i intent) (Project, bool) {
	for _, project := range projects {
		if project.ID == i.ProjectID && project.Revision == i.Revision {
			return project, true
		}
	}
	return Project{}, false
}

func (d dialog) render(ctx context.Context, view screen) ([]Call, error) {
	if err := d.clearButtons(ctx); err != nil {
		return nil, err
	}
	keyboard, err := view.keyboard(inlineEnabled(d.directory), func(i intent) (string, error) { return d.addButton(ctx, i) })
	if err != nil {
		return nil, err
	}
	u := d.update
	if u.CallbackQueryID != "" {
		messageID := u.MessageID
		if view.paymentURL != "" {
			messageID = 0
		}
		return []Call{answerCallback(u.CallbackQueryID, ""), view.card(u.ChatID, messageID, keyboard)}, nil
	}
	return []Call{view.card(u.ChatID, 0, keyboard)}, nil
}

func (view screen) keyboard(inline bool, add func(intent) (string, error)) ([][]wireButton, error) {
	keyboard := view.linkKeyboard()
	for rowIndex, row := range view.rows {
		buttons := make([]wireButton, 0, len(row))
		for _, button := range row {
			if inline {
				if query := switchQuery(button.intent); query != "" {
					buttons = append(buttons, wireButton{Text: button.label, Switch: query, Style: view.style(rowIndex, button.intent)})
					continue
				}
			}
			handle, err := add(button.intent)
			if err != nil {
				return nil, err
			}
			buttons = append(buttons, wireButton{Text: button.label, Data: handle, Style: view.style(rowIndex, button.intent)})
		}
		keyboard = append(keyboard, buttons)
		if inline && len(row) > 0 && row[0].intent.View == orderSearch && view.filters {
			keyboard = append(keyboard, []wireButton{{Text: view.locale.text("paidFilter"), Switch: "orders?status=paid&search="}, {Text: view.locale.text("waitingFilter"), Switch: "orders?status=waiting&search="}, {Text: view.locale.text("expiredFilter"), Switch: "orders?status=expired&search="}})
		}
	}
	return keyboard, nil
}

type wireButton struct {
	Text   string    `json:"text"`
	Data   string    `json:"callback_data,omitempty"`
	URL    string    `json:"url,omitempty"`
	Switch string    `json:"switch_inline_query_current_chat,omitempty"`
	Style  string    `json:"style,omitempty"`
	Copy   *copyText `json:"copy_text,omitempty"`
}

type copyText struct {
	Text string `json:"text"`
}

func (s screen) linkKeyboard() [][]wireButton {
	var row []wireButton
	if s.paymentURL != "" {
		row = append(row, wireButton{Text: s.locale.text("openPayment"), URL: s.paymentURL, Style: "primary"})
	}
	if s.copyValue != "" && len(s.copyValue) <= 256 && s.copyLabel != "" {
		row = append(row, wireButton{Text: s.copyLabel, Copy: &copyText{Text: s.copyValue}})
	}
	if len(row) == 0 {
		return nil
	}
	return [][]wireButton{row}
}

func messageCall(chatID, messageID int64, text string, keyboard [][]wireButton) Call {
	method := "sendMessage"
	payload := map[string]any{
		"chat_id": chatID, "text": text, "parse_mode": "HTML",
		"link_preview_options": map[string]bool{"is_disabled": true},
	}
	if messageID != 0 {
		method = "editMessageText"
		payload["message_id"] = messageID
	} else {
		payload["protect_content"] = true
	}
	if len(keyboard) > 0 {
		payload["reply_markup"] = map[string]any{"inline_keyboard": keyboard}
	}
	return wireCall(method, payload)
}

func answerCallback(id, text string) Call {
	p := map[string]string{"callback_query_id": id}
	if text != "" {
		p["text"] = text
	}
	return wireCall("answerCallbackQuery", p)
}

func inlineReply(l language, id string) Call {
	return wireCall("answerInlineQuery", map[string]any{
		"inline_query_id": id, "results": []struct{}{}, "is_personal": true, "cache_time": 0,
		"button": map[string]string{
			"text": l.text("inlineFallback"), "start_parameter": deepLinkParameter,
		},
	})
}

func wireCall(method string, payload any) Call {
	raw, err := json.Marshal(payload)
	if err != nil {
		// Internal calls are built solely from JSON primitives.
		panic(err)
	}
	return Call{Method: method, Payload: raw}
}
