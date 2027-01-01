package dialog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html"
	"math/big"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/smisla-net/huetix/backend/gateway/telegrammanage"
)

const (
	projectPageSize = 6
	orderPageSize   = 6
	maxOrderPage    = 99
)

type button struct {
	label  string
	intent intent
}

type screen struct {
	text                 string
	rich                 string
	rows                 [][]button
	paymentURL           string
	confirmedInvoice     invoiceRecord
	copyLabel, copyValue string
	filters              bool
	primary              string
	period               int
	locale               language
}

func (l language) homeButton() button {
	return button{l.text("menu"), intent{View: "home"}}
}

func (l language) projectsButton() button {
	return button{l.text("projects"), intent{View: "projects"}}
}

func (l language) ownIDButton() button {
	return button{l.text("myID"), intent{View: "id"}}
}

func (l language) helpButton() button {
	return button{l.text("help"), intent{View: "help"}}
}

func (l language) ownID(user telegrammanage.UserID) string {
	return l.text("ownIDTitle") + strconv.FormatInt(int64(user), 10) +
		l.text("ownIDNote")
}

func (l language) idScreen(user telegrammanage.UserID) screen {
	return screen{text: l.ownID(user), copyLabel: l.text("copyID"), copyValue: strconv.FormatInt(int64(user), 10),
		rows: [][]button{{l.homeButton(), l.helpButton()}}}
}

func (l language) welcome(projects []Project, recent *Project) screen {
	if len(projects) == 0 {
		return screen{text: l.text("noProjects"), primary: "id", rows: [][]button{{l.ownIDButton(), l.helpButton()}, {l.menuButton()}}}
	}
	note := l.text("welcomeNote")
	v := screen{primary: projectSearch}
	names := l.projectLabels(projects)
	if recent != nil {
		note = l.text("recentNote")
		v.rows = append(v.rows, []button{{"↗ " + names[recent.ID], projectIntent(*recent, "project")}})
		v.primary = "project"
	} else if len(projects) <= 2 {
		for _, p := range projects {
			v.rows = append(v.rows, []button{{"📁 " + names[p.ID], projectIntent(p, "project")}})
		}
	}
	heading := fmt.Sprintf(l.text("projectsCount"), len(projects))
	v.text = "👋 <b>Huetix</b>\n" + heading + "\n\n" + note
	v.rich = "<h2>👋 Huetix</h2><p>" + heading + "</p><p>" + note + "</p>"
	v.rows = append(v.rows, []button{{l.text("findProject"), intent{View: projectSearch}}}, []button{l.projectsButton(), l.ownIDButton(), l.helpButton()}, []button{l.menuButton()})
	return v
}

func (l language) helpScreen() screen {
	return screen{text: l.text("helpTitle") +
		l.text("helpProject") +
		l.text("helpOrder") +
		l.text("helpLink") +
		l.text("helpAccess"),
		primary: projectSearch, rows: [][]button{{{l.text("findProject"), intent{View: projectSearch}}}, {l.ownIDButton(), l.homeButton()}, {l.menuButton()}}}
}

// Keep visible names distinct when two projects have identical display names.
func (l language) projectLabels(projects []Project) map[string]string {
	counts := make(map[string]int, len(projects))
	for _, p := range projects {
		counts[strings.ToLower(l.projectName(p))]++
	}
	names := make(map[string]string, len(projects))
	for _, p := range projects {
		name := l.projectName(p)
		if counts[strings.ToLower(name)] > 1 {
			name += " · " + p.ID[max(0, len(p.ID)-6):]
		}
		names[p.ID] = name
	}
	return names
}

func (l language) unavailableScreen(reason string) screen {
	return screen{text: l.text("unavailable") + reason,
		rows: [][]button{{l.projectsButton(), l.homeButton()}}}
}

func (l language) projectList(projects []Project, i intent) screen {
	search := strings.ToLower(i.Search)
	matches := make([]Project, 0, len(projects))
	for _, p := range projects {
		if strings.Contains(strings.ToLower(p.Name), search) {
			matches = append(matches, p)
		}
	}
	if len(matches) == 0 {
		if i.Search == "" {
			return l.welcome(nil, nil)
		}
		return screen{text: l.text("projectsEmpty"),
			rows: [][]button{{{l.text("newSearch"), intent{View: projectSearch}}, l.projectsButton()}, {l.homeButton()}}}
	}
	last := (len(matches) - 1) / projectPageSize
	page := min(max(i.Page, 0), last)
	start := page * projectPageSize
	end := min(start+projectPageSize, len(matches))
	view := screen{text: fmt.Sprintf(l.text("projectsPage"), len(matches)), primary: projectSearch}
	if i.Search != "" {
		view.text = fmt.Sprintf(l.text("projectResults"), len(matches))
	}
	if last > 0 {
		view.text += fmt.Sprintf(l.text("projectPager"), page+1, last+1)
	}
	names := l.projectLabels(projects)
	for _, p := range matches[start:end] {
		view.rows = append(view.rows, []button{{"📁 " + names[p.ID], projectIntent(p, "project")}})
	}
	view.pageButtons(l, i, page, page < last)
	searchButton := button{l.text("findProject"), intent{View: projectSearch}}
	if i.Search != "" {
		view.rows = append(view.rows, []button{searchButton, l.projectsButton()}, []button{l.homeButton()})
	} else {
		view.rows = append(view.rows, []button{searchButton, l.homeButton()})
	}
	return view
}

func (d dialog) projectScreen(p Project) screen {
	view := screen{text: "📁 <b>" + html.EscapeString(d.locale.projectName(p)) + "</b>"}
	var actions []string
	var read []button
	hasOrders := p.Mask&telegrammanage.PermitOrdersRead != 0
	if hasOrders {
		read = append(read, button{d.locale.text("orders"), projectIntent(p, "orders")})
		actions = append(actions, d.locale.text("ordersHint"))
	}
	if p.Mask&telegrammanage.PermitMetricsRead != 0 {
		i := projectIntent(p, "metrics")
		i.Days = 7
		read = append(read, button{d.locale.text("metrics"), i})
		actions = append(actions, d.locale.text("metricsHint"))
	}
	if hasOrders {
		view.primary = orderSearch
		view.rows = append(view.rows, []button{{d.locale.text("findOrder"), projectIntent(p, orderSearch)}})
	}
	if len(read) != 0 {
		view.rows = append(view.rows, read)
	}
	if p.Mask&telegrammanage.PermitInvoiceCreate != 0 {
		var links []button
		if _, ok := d.directory.(Issuer); ok {
			links = append(links, button{d.locale.text("createLink"), projectIntent(p, invoiceAmount)})
			actions = append(actions, d.locale.text("createLinkHint"))
		}
		if _, ok := d.directory.(LinkReader); ok {
			links = append(links, button{d.locale.text("latestLink"), projectIntent(p, invoiceLast)})
			if len(links) == 1 {
				actions = append(actions, d.locale.text("latestLinkHint"))
			}
		}
		if len(links) != 0 {
			view.rows = append(view.rows, links)
		}
	}
	if len(actions) == 0 {
		view.text += d.locale.text("noProjectActions")
	} else {
		view.text += "\n\n" + strings.Join(actions, "\n")
	}
	view.rows = append(view.rows, []button{{d.locale.text("switchProject"), intent{View: projectSearch}}, d.locale.homeButton()}, []button{d.locale.menuButton()})
	return view
}

// A project card is useful before another tap, without inferring analytics
// access from a right to see individual orders.
func (d dialog) projectOverview(ctx context.Context, p Project) (screen, error) {
	v := d.projectScreen(p)
	if p.Mask&telegrammanage.PermitMetricsRead == 0 {
		return v, nil
	}
	m, err := d.directory.Metrics(ctx, d.tx, p.ID, 1)
	if err != nil {
		return screen{}, err
	}
	if !validCounts(m) {
		return screen{}, errors.New("telegram_dialog_invalid_metrics_projection")
	}
	title := html.EscapeString(d.locale.projectName(p))
	summary := fmt.Sprintf(d.locale.text("daySummary"), m.Total)
	details := fmt.Sprintf(d.locale.text("dayDetails"), m.Paid, m.Pending)
	if m.Expired > 0 {
		details += fmt.Sprintf(d.locale.text("dayExpired"), m.Expired)
	}
	if other := m.Total - m.Paid - m.Pending - m.Expired; other > 0 {
		details += fmt.Sprintf(d.locale.text("dayOther"), other)
	}
	if m.Total == 0 {
		summary = d.locale.text("dayEmpty")
		details = d.locale.text("daySeeLonger")
	}
	v.text = "📁 <b>" + title + "</b>\n" + summary + "\n\n" + details
	v.rich = "<h2>📁 " + title + "</h2><p>" + summary + "</p><blockquote>" + strings.ReplaceAll(details, "\n", "<br>") + "</blockquote>"
	return v, nil
}

func validCounts(m Metrics) bool {
	return m.Total >= 0 && m.Paid >= 0 && m.Pending >= 0 && m.Expired >= 0 &&
		m.Paid <= m.Total && m.Pending <= m.Total-m.Paid && m.Expired <= m.Total-m.Paid-m.Pending
}

func (d dialog) ordersScreen(ctx context.Context, s *session, p Project, i intent) (screen, error) {
	title := html.EscapeString(d.locale.projectName(p))
	back := button{d.locale.text("backProject"), projectIntent(p, "project")}
	switch i.View {
	case orderSearch:
		s.prompt = orderSearch
		return screen{text: d.locale.text("orderSearchTitle") + title + d.locale.text("orderSearchPrompt"),
			rows: [][]button{{{d.locale.text("backOrders"), projectIntent(p, "orders")}, back}, {d.locale.homeButton()}}}, nil
	case "order":
		order, err := d.directory.Order(ctx, d.tx, p.ID, i.OrderID)
		list := i
		list.View, list.OrderID = "orders", ""
		rows := [][]button{{{d.locale.text("backOrders"), list}, back}, {d.locale.homeButton()}}
		if errors.Is(err, sql.ErrNoRows) || (err == nil && order.ID == "") {
			return screen{text: d.locale.text("orderUnavailable"), rows: rows}, nil
		}
		if err != nil {
			return screen{}, err
		}
		if order.ID != i.OrderID {
			return screen{}, errors.New("telegram_dialog_invalid_order_projection")
		}
		view := d.locale.orderCard(title, order, time.Now())
		view.rows = [][]button{{{d.locale.text("refresh"), i}, {d.locale.text("findOrder"), projectIntent(p, orderSearch)}}, {{d.locale.text("backOrders"), list}, back}}
		view.primary = "order"
		return view, nil
	}

	page := min(max(i.Page, 0), maxOrderPage)
	result, err := d.directory.Orders(ctx, d.tx, p.ID, i.Search, page*orderPageSize, orderPageSize)
	if err != nil {
		return screen{}, err
	}
	if len(result.Orders) > orderPageSize || (result.HasMore && len(result.Orders) != orderPageSize) {
		return screen{}, errors.New("telegram_dialog_invalid_order_page")
	}
	view := screen{text: d.locale.text("ordersTitle") + title, filters: true, primary: orderSearch, locale: d.locale}
	if len(result.Orders) == 0 {
		view.text += d.locale.text("ordersEmpty")
		if i.Search != "" {
			view.text += d.locale.text("ordersEmptyHint")
		}
	} else {
		view.text += fmt.Sprintf(d.locale.text("orderPager"), page+1)
	}
	for _, order := range result.Orders {
		if order.ID == "" || len(order.ID) > 256 {
			return screen{}, errors.New("telegram_dialog_invalid_order_projection")
		}
		detail := i
		detail.View, detail.OrderID, detail.Page = "order", order.ID, page
		status := d.locale.orderStatus(order.Status)
		short := []rune(label(order.ID, 256))
		if len(short) > 12 {
			short = append([]rune("…"), short[len(short)-8:]...)
		}
		name := status.icon + " " + string(short)
		if amount := orderAmount(order); amount != "" {
			name = status.icon + " " + html.UnescapeString(amount) + "  ·  " + string(short)
		}
		view.rows = append(view.rows, []button{{name, detail}})
	}
	view.pageButtons(d.locale, i, page, result.HasMore && page < maxOrderPage)
	view.rows = append(view.rows, []button{{d.locale.text("findOrder"), projectIntent(p, orderSearch)}})
	nav := []button{back, d.locale.homeButton()}
	if i.Search != "" {
		nav = []button{{d.locale.text("allOrders"), projectIntent(p, "orders")}, back}
	}
	view.rows = append(view.rows, nav)
	return view, nil
}

func (l language) orderCard(title string, order Order, now time.Time) screen {
	id := "<code>" + html.EscapeString(label(order.ID, 96)) + "</code>"
	headline := l.orderStatus(order.Status).caption()
	if amount := orderAmount(order); amount != "" {
		headline += " · " + amount
	}
	text := "<b>" + headline + "</b>\n" + title + l.text("orderIDBlock") + id
	rich := "<h2>" + headline + "</h2><p>" + title + l.text("orderIDRich") + id + "</blockquote>"
	if !order.CreatedAt.IsZero() {
		date := l.text("created") + l.dateInUTC(order.CreatedAt)
		if age := l.orderAge(order.CreatedAt, now); age != "" {
			date += " · " + age
		}
		text += "\n" + date
		rich += "<p>" + date + "</p>"
	}
	v := screen{text: text, rich: rich}
	if order.ID != "" && label(order.ID, 96) == order.ID {
		v.copyLabel, v.copyValue = l.text("copyNumber"), order.ID
	}
	return v
}

func (l language) orderAge(created, now time.Time) string {
	elapsed := now.Sub(created)
	switch {
	case elapsed < 0:
		return ""
	case elapsed < time.Minute:
		return l.text("ageNow")
	case elapsed < time.Hour:
		return fmt.Sprintf(l.text("ageMinutes"), elapsed/time.Minute)
	case elapsed < 24*time.Hour:
		return fmt.Sprintf(l.text("ageHours"), elapsed/time.Hour)
	case elapsed < 48*time.Hour:
		return l.text("ageDay")
	default:
		return fmt.Sprintf(l.text("ageDays"), elapsed/(24*time.Hour))
	}
}

func (l language) dateInUTC(at time.Time) string {
	layout := "2006-01-02 15:04"
	if l == russian {
		layout = "02.01.2006 15:04"
	}
	return at.UTC().Format(layout) + " UTC"
}

func (d dialog) metricsScreen(ctx context.Context, p Project, days int) (screen, error) {
	if days != 1 && days != 30 {
		days = 7
	}
	m, err := d.directory.Metrics(ctx, d.tx, p.ID, days)
	if err != nil {
		return screen{}, err
	}
	if !validCounts(m) {
		return screen{}, errors.New("telegram_dialog_invalid_metrics_projection")
	}
	period := d.locale.text("lastPeriod") + d.locale.metricsPeriod(days)
	title := html.EscapeString(d.locale.projectName(p))
	text := d.locale.text("metricsTitle") + title + " · " + period + "\n\n"
	rich := d.locale.text("metricsRich") + title + " · " + period + "</p><table bordered compact>"
	indicators := []struct{ label, value string }{
		{d.locale.text("metricsTotal"), strconv.FormatInt(m.Total, 10)},
		{d.locale.text("metricsPaid"), strconv.FormatInt(m.Paid, 10)},
		{d.locale.text("metricsWaiting"), strconv.FormatInt(m.Pending, 10)},
		{d.locale.text("metricsExpired"), strconv.FormatInt(m.Expired, 10)},
	}
	if other := m.Total - m.Paid - m.Pending - m.Expired; other != 0 {
		indicators = append(indicators, struct{ label, value string }{d.locale.text("metricsOther"), strconv.FormatInt(other, 10)})
	}
	for _, row := range indicators {
		text += row.label + "  <b>" + row.value + "</b>\n"
		rich += "<tr><td>" + row.label + "</td><td align=\"right\"><b>" + row.value + "</b></td></tr>"
	}
	rich += "</table>"
	if m.Total > 0 {
		ratio := new(big.Rat).SetFrac64(m.Paid, m.Total)
		ratio.Mul(ratio, big.NewRat(100, 1))
		paidShare := ratio.FloatString(1)
		if d.locale == russian {
			paidShare = strings.Replace(paidShare, ".", ",", 1) + " %"
		} else {
			paidShare += "%"
		}
		text += d.locale.text("metricsShare") + paidShare + "</b>"
		rich += d.locale.text("metricsShareRich") + paidShare + "</b></p>"
	}
	if m.Total == 0 {
		text = d.locale.text("metricsTitle") + title + " · " + period + d.locale.text("metricsEmpty")
		rich = ""
	}
	view := screen{text: strings.TrimRight(text, "\n"), rich: rich, period: days}
	var periods []button
	for _, option := range []int{1, 7, 30} {
		i := projectIntent(p, "metrics")
		i.Days = option
		name := d.locale.metricsPeriod(option)
		if days == option {
			name = "✓ " + name
		}
		periods = append(periods, button{name, i})
	}
	refresh := projectIntent(p, "metrics")
	refresh.Days = days
	view.rows = [][]button{periods, {{d.locale.text("refresh"), refresh}, {d.locale.text("backProject"), projectIntent(p, "project")}}}
	return view, nil
}

func (l language) metricsPeriod(days int) string {
	if days == 1 {
		return l.text("periodHours")
	}
	return fmt.Sprintf(l.text("periodDays"), days)
}

func projectIntent(p Project, view string) intent {
	return intent{View: view, ProjectID: p.ID, Revision: p.Revision}
}

func (s *screen) pageButtons(l language, i intent, page int, next bool) {
	var row []button
	if page > 0 {
		prev := i
		prev.Page = page - 1
		row = append(row, button{l.text("previousPage"), prev})
	}
	if next {
		next := i
		next.Page = page + 1
		row = append(row, button{l.text("nextPage"), next})
	}
	if len(row) != 0 {
		s.rows = append(s.rows, row)
	}
}

func orderAmount(o Order) string {
	asset := label(o.Asset, 24)
	if !displayAmount.MatchString(o.Amount) || asset == "" {
		return ""
	}
	return o.Amount + " " + html.EscapeString(asset)
}

type orderState struct {
	icon  string
	label string
}

func (s orderState) caption() string {
	return s.icon + " " + s.label
}

func (l language) orderStatus(status string) orderState {
	switch status {
	case "paid", "success", "confirmed":
		return orderState{"✅", l.text("statusPaid")}
	case "waiting", "pending":
		return orderState{"⏳", l.text("statusWaiting")}
	case "expired":
		return orderState{"⌛", l.text("statusExpired")}
	case "canceled", "cancelled":
		return orderState{"✕", l.text("statusCancelled")}
	default:
		return orderState{"▫️", l.text("statusUnknown")}
	}
}

func (l language) projectName(p Project) string {
	name := label(p.Name, 48)
	if name == "" {
		return l.text("unnamed")
	}
	return name
}

// label preserves ordinary text while stripping markup, link punctuation and
// line and direction controls. The caller still escapes HTML text fields.
func label(value string, limit int) string {
	var out strings.Builder
	count, space := 0, false
	for _, r := range value {
		if !(unicode.IsLetter(r) || unicode.IsNumber(r) || r == '-' || r == '_') {
			space = count > 0
			continue
		}
		if space {
			if count == limit-1 {
				break
			}
			out.WriteByte(' ')
			count++
			space = false
		}
		if count == limit {
			break
		}
		out.WriteRune(r)
		count++
	}
	return out.String()
}
