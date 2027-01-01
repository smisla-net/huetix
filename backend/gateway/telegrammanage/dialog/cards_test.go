package dialog

import (
	"context"
	"database/sql"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/telegrammanage"
)

func TestProjectCardShowsAndScopesOnlyGrantedActions(t *testing.T) {
	p := Project{ID: "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Name: "Северная студия", Revision: 3, Mask: telegrammanage.PermitOrdersRead}
	d := dialog{locale: russian, directory: &testDirectory{}}
	view := d.projectScreen(p)
	if !strings.Contains(view.text, "Поиск по номеру") || strings.Contains(view.text, "Статистика") || strings.Contains(view.text, "USDT") {
		t.Fatalf("orders-only summary = %q", view.text)
	}
	if got := cardButton(t, view, "Найти заказ"); got != projectIntent(p, orderSearch) {
		t.Fatalf("search intent = %+v", got)
	}
	p.Mask = telegrammanage.PermitMetricsRead
	view = d.projectScreen(p)
	if !strings.Contains(view.text, "Статистика за сутки") || strings.Contains(view.text, "Поиск по номеру") {
		t.Fatalf("metrics-only summary = %q", view.text)
	}
	for _, row := range view.rows {
		for _, b := range row {
			if b.intent.View == orderSearch || b.intent.View == "orders" || b.intent.View == invoiceAmount {
				t.Fatalf("metrics-only project emitted %q", b.intent.View)
			}
		}
	}
}

type cardsDirectory struct {
	testDirectory
	metrics     Metrics
	days        int
	order       Order
	orderReads  int
	orderID     string
	lastProject string
}

func (d *cardsDirectory) Metrics(_ context.Context, _ *sql.Tx, project string, days int) (Metrics, error) {
	d.days, d.lastProject = days, project
	return d.metrics, nil
}

func (d *cardsDirectory) Order(_ context.Context, _ *sql.Tx, project, id string) (Order, error) {
	d.orderReads++
	d.orderID, d.lastProject = id, project
	return d.order, nil
}

func TestOrderCardRefreshAndBackRetainIntentAndRenderFreshStatus(t *testing.T) {
	p := Project{ID: "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Name: "Северная студия", Revision: 6, Mask: telegrammanage.PermitOrdersRead}
	created := time.Date(2026, 12, 13, 13, 22, 0, 0, time.UTC)
	dir := &cardsDirectory{order: Order{ID: "sm0_1", Status: "waiting", Amount: "84.500000", Asset: "USD", CreatedAt: created}}
	d := dialog{locale: russian, directory: dir}
	i := projectIntent(p, "order")
	i.OrderID, i.Search, i.Page = "sm0_1", "sm0", 2
	view, err := d.ordersScreen(t.Context(), &session{}, p, i)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"Северная студия", "Ожидает оплаты", "<code>sm0_1</code>", "84.500000 USD", "13.12.2026 13:22 UTC"} {
		if !strings.Contains(view.text, value) || !strings.Contains(view.rich, value) {
			t.Errorf("order render omitted %q", value)
		}
	}
	if !strings.Contains(view.rich, "<blockquote>") || strings.Contains(view.text, "<blockquote>") {
		t.Fatalf("rich-only order markup missing or leaked into fallback")
	}
	refresh := cardButton(t, view, "Обновить")
	back := cardButton(t, view, "Заказы")
	if refresh != i || back.View != "orders" || back.Search != i.Search || back.Page != i.Page || back.OrderID != "" {
		t.Fatalf("refresh %+v back %+v", refresh, back)
	}
	dir.order.Status = "paid"
	view, err = d.ordersScreen(t.Context(), &session{}, p, refresh)
	if err != nil || dir.orderReads != 2 || dir.lastProject != p.ID || dir.orderID != i.OrderID ||
		!strings.Contains(view.text, "✅ Оплачен") || strings.Contains(view.text, "Ожидает оплаты") {
		t.Fatalf("second order read = %+v, %v", view, err)
	}
	if got := russian.orderCard("Проект", dir.order, created.Add(time.Hour+time.Minute)); !strings.Contains(got.text, "1 ч назад") {
		t.Fatalf("created age omitted: %q", got.text)
	}
	if got := russian.orderAge(created, created.Add(-time.Minute)); got != "" {
		t.Fatalf("future order reported age %q", got)
	}
}

func TestMetricsPeriodsUseExactProjectAndSafePaidShare(t *testing.T) {
	p := Project{ID: "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Name: "Северная <script>\u202e", Revision: 6, Mask: telegrammanage.PermitMetricsRead}
	dir := &cardsDirectory{metrics: Metrics{Total: math.MaxInt64, Paid: math.MaxInt64 / 2}}
	d := dialog{locale: russian, directory: dir}
	for _, days := range []int{1, 7, 30} {
		view, err := d.metricsScreen(t.Context(), p, days)
		if err != nil || dir.days != days || dir.lastProject != p.ID {
			t.Fatalf("metrics read period %d: %v", days, err)
		}
		if !strings.Contains(view.text, "50,0 %") || !strings.Contains(view.rich, "50,0 %") ||
			!strings.Contains(view.rich, "<table bordered compact>") || strings.Contains(view.rich, "<script>") ||
			strings.Contains(view.text, "<table") {
			t.Fatalf("invalid metrics render for period %d: %+v", days, view)
		}
		now := cardButton(t, view, "Обновить")
		if now.Days != days || now.Revision != p.Revision || now.ProjectID != p.ID {
			t.Fatalf("refresh = %+v", now)
		}
		for _, option := range []int{1, 7, 30} {
			if option != days {
				if intent := cardButton(t, view, russian.metricsPeriod(option)); intent.Days != option || intent.ProjectID != p.ID {
					t.Fatalf("period option = %+v", intent)
				}
			}
		}
	}
	dir.metrics = Metrics{}
	view, err := d.metricsScreen(t.Context(), p, 1)
	if err != nil || strings.Contains(view.text, "Доля оплаченных") {
		t.Fatalf("zero totals rendered a ratio: %+v, %v", view, err)
	}
	dir.metrics = Metrics{Total: 1, Paid: 2}
	if _, err := d.metricsScreen(t.Context(), p, 1); err == nil {
		t.Fatal("inconsistent metrics accepted")
	}
}

func cardButton(t *testing.T, view screen, label string) intent {
	t.Helper()
	for _, row := range view.rows {
		for _, b := range row {
			if strings.Contains(b.label, label) {
				return b.intent
			}
		}
	}
	t.Fatalf("button %q missing", label)
	return intent{}
}

func TestMenuCurrentProjectAndCopyActions(t *testing.T) {
	a := Project{ID: "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Name: "Studio", Revision: 2, Mask: telegrammanage.PermitOrdersRead}
	b := Project{ID: "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Name: "Studio", Revision: 2, Mask: telegrammanage.PermitOrdersRead}
	dir := &testDirectory{projects: []Project{a, b}}
	d := dialog{locale: russian, directory: dir}
	s := session{projectID: a.ID, revision: a.Revision, prompt: invoiceAmount}
	v, err := d.navigate(t.Context(), &s, intent{View: "home"})
	if err != nil || s.prompt != "" || cardButton(t, v, "aaaaaa") != projectIntent(a, "project") || v.primary != "project" {
		t.Fatal("resume mismatch")
	}
	dir.projects[0].Revision++
	v, err = d.navigate(t.Context(), &s, intent{View: "home"})
	if err != nil || s != (session{}) || v.primary != projectSearch || cardButton(t, v, "aaaaaa").Revision != 3 {
		t.Fatal("revision change retained a shortcut")
	}
	dir.projects = []Project{b}
	s = session{projectID: a.ID, revision: 2}
	v, err = d.navigate(t.Context(), &s, intent{View: "home"})
	if err != nil || s != (session{}) || strings.Contains(v.text, "последним") {
		t.Fatal("revoked project retained")
	}
	for _, v := range []screen{russian.idScreen(123456), russian.orderCard("Studio", Order{ID: "sm0_abc"}, time.Time{})} {
		b := v.linkKeyboard()[0][0]
		if b.Copy == nil || b.Copy.Text != v.copyValue || b.URL != "" || b.Switch != "" || b.Data != "" {
			t.Fatal("invalid copy action")
		}
	}
	for _, id := range []string{"", "a\nb", "<id>", strings.Repeat("x", 97)} {
		if len(russian.orderCard("Studio", Order{ID: id}, time.Time{}).linkKeyboard()) != 0 {
			t.Fatal("copied an altered id")
		}
	}
	if len((screen{copyLabel: "Copy", copyValue: strings.Repeat("x", 257)}).linkKeyboard()) != 0 {
		t.Fatal("oversized copy")
	}
}

func TestPrimaryAndFilterLayout(t *testing.T) {
	p := Project{ID: "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Name: "Studio", Revision: 1, Mask: telegrammanage.PermitOrdersRead | telegrammanage.PermitMetricsRead}
	d := dialog{locale: russian, directory: &testDirectory{projects: []Project{p}}}
	orders, err := d.ordersScreen(t.Context(), &session{}, p, projectIntent(p, "orders"))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []screen{d.projectScreen(p), orders} {
		keys, err := v.keyboard(true, func(i intent) (string, error) { return "handle", nil })
		if err != nil {
			t.Fatal(err)
		}
		var primary, filters int
		for _, row := range keys {
			for _, b := range row {
				if b.Style == "primary" {
					primary++
				}
				if strings.Contains(b.Switch, "status=") {
					filters++
				}
			}
		}
		if primary != 1 || (v.filters && filters != 3) || (!v.filters && filters != 0) {
			t.Fatal("misplaced accent or status shortcuts")
		}
	}
}
