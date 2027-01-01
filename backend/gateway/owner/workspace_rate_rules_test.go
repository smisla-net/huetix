package owner

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

func TestWorkspaceRateRulesExactAndWindowed(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	past, end := now.Add(-time.Minute), now.Add(time.Minute)
	fixture := []struct {
		rule         WorkspaceRateRule
		market, want string
	}{
		{WorkspaceRateRule{Mode: "adjust", Value: "0.01", Correction: "percent"}, "150.123456789012345678", "150.1384691346912469125678"},
		{WorkspaceRateRule{Mode: "adjust", Value: "0.12345", Correction: "factor"}, "1.2345", "0.152399025"},
		{WorkspaceRateRule{Mode: "adjust", Value: "-0.07", Correction: "offset"}, "0.07", ""},
		{WorkspaceRateRule{Mode: "manual", Value: "148", Start: &past, End: &end}, "", "148"},
		{WorkspaceRateRule{Mode: "manual", Value: "148", Start: &past, End: &now}, "", ""},
		{WorkspaceRateRule{Mode: "manual", Value: "148", Start: &end, End: &end}, "", ""},
	}
	for _, item := range fixture {
		if got, ok := WorkspaceEffectiveRate(item.rule, item.market, now); got != item.want || ok != (item.want != "") {
			t.Errorf("%+v against %q = %q, %v; want %q", item.rule, item.market, got, ok, item.want)
		}
	}
}

func TestWorkspaceRateRulesMountedPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db := isolatedDashboardPostgres(t, ctx)
	_, err := db.ExecContext(ctx, SchemaSQL+`
CREATE SCHEMA huetix_coss;
CREATE TABLE huetix_coss.preferences(
 scope text NOT NULL, section text NOT NULL, revision bigint NOT NULL, settings jsonb NOT NULL, changed_at timestamptz, sealed bytea,
 PRIMARY KEY(scope,section));
`+strings.ReplaceAll(FactorSchema, "TO huetix_runtime", "TO CURRENT_USER"))
	if err != nil {
		t.Fatal(err)
	}
	const user, password = "rates-owner", "synthetic-rates-password"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(db, Config{Origin: testOrigin, Username: user, PasswordHash: string(hash), Sources: &NetworkSources{Key: make([]byte, 32), Market: func(context.Context) map[string]MarketRate {
		now := time.Now()
		return map[string]MarketRate{
			"usdt.bep20":                {Rate: "1.005", Source: "fixture", Observed: now},
			"usdt.bep20/EUR":            {Rate: "0.9045", Source: "fixture/FX", Observed: now},
			"usdt.bep20/KWD":            {Rate: "0.309", Source: "fixture/FX", Observed: now.Add(-time.Hour)},
			"usdt.bep20/EUR@dexpaprika": {Rate: "0.9", Source: "dexpaprika-fixture/FX", Observed: now.Add(-time.Hour)},
			"usdt.bep20/EUR@kraken":     {Rate: "0.804", Source: "kraken-fixture/FX", Observed: now},
		}
	}}})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	svc.Mount(router)
	browser := ownerTestBrowser{t: t, router: router}
	const root = "/api/admin/workspace/"
	browser.call(http.MethodGet, root+"rate-rules", nil, "", http.StatusForbidden)
	browser.csrf = browser.call(http.MethodPost, "/api/auth/login", gin.H{"username": user, "password": password}, testOrigin, http.StatusOK).Data["csrf_token"].(string)
	project := browser.call(http.MethodPost, "/api/admin/projects", gin.H{"name": "Rates"}, testOrigin, http.StatusCreated).Data["project_id"].(string)
	const pair = "usdt.bep20/JPY"
	path := root + "projects/" + project + "/rate-rules"
	now := time.Now().UTC()
	begin, end := now.Add(-time.Minute), now.Add(time.Hour)
	request := workspaceRateWrite{Keys: []string{pair}, Rule: WorkspaceRateRule{Mode: "manual", Value: "150", Start: &begin, End: &end}}
	checked := browser.call(http.MethodPost, path, request, testOrigin, http.StatusOK)
	if checked.Data["revision"] != float64(1) || checked.Data["updated"] != float64(1) {
		t.Fatal(checked.raw)
	}
	rule, ok, err := WorkspaceRule(ctx, db, project, "usdt.bep20", "JPY")
	if err != nil || !ok || rule.Value != "150" {
		t.Fatal(rule, ok, err)
	}
	browser.call(http.MethodPost, path, request, testOrigin, http.StatusConflict)
	browser.call(http.MethodGet, root+"projects/prj_44444444444444444444444444444444/rate-rules", nil, testOrigin, http.StatusNotFound)
	request.Rule.Value = "149"
	request.Rule.Bounds = &WorkspaceRateBounds{Minimum: "149", Maximum: "1500", Low: "149", High: "200"}
	request.Rule.ProjectLocked = true
	browser.call(http.MethodPost, root+"rate-rules", request, testOrigin, http.StatusOK)
	rule, ok, err = WorkspaceRule(ctx, db, project, "usdt.bep20", "JPY")
	if err != nil || !ok || rule.Value != "149" {
		t.Fatal(rule, ok, err)
	}
	pricePath := root + "projects/" + project + "/invoice-price"
	standalone := browser.call(http.MethodPost, root+"invoice-price", gin.H{"amount": "149", "method": "usdt.bep20", "currency": "JPY"}, testOrigin, http.StatusOK)
	for _, outside := range []string{"148", "1501"} {
		browser.call(http.MethodPost, pricePath, gin.H{"amount": outside, "method": "usdt.bep20", "currency": "JPY"}, testOrigin, http.StatusConflict)
	}
	if standalone.Data["rate"] != "149" || standalone.Data["bounds"].(map[string]any)["minimum"] != "149" {
		t.Fatal(standalone.raw)
	}
	result := browser.call(http.MethodPost, pricePath, gin.H{"amount": "149", "method": "usdt.bep20", "currency": "JPY"}, testOrigin, http.StatusOK)
	if result.Data["usd"] != "1.01" || result.Data["rate"] != "149" {
		t.Fatal(result.raw)
	}
	browser.call(http.MethodPost, pricePath, gin.H{"amount": "149.5", "method": "usdt.bep20", "currency": "JPY"}, testOrigin, http.StatusBadRequest)
	result = browser.call(http.MethodPost, pricePath, gin.H{"amount": "9.00", "method": "usdt.bep20", "currency": "EUR"}, testOrigin, http.StatusOK)
	if result.Data["usd"] != "10.00" || result.Data["rate"] != "0.9045" {
		t.Fatal(result.raw)
	}
	browser.call(http.MethodPost, pricePath, gin.H{"amount": "149", "method": "usdt.bep20", "currency": "KWD"}, testOrigin, http.StatusConflict)
	browser.call(http.MethodPost, pricePath, gin.H{"amount": "149", "method": "usdt.bep20", "currency": "RUB"}, testOrigin, http.StatusConflict)
	update := workspaceRateWrite{Revision: 1, Keys: []string{pair}, Rule: WorkspaceRateRule{Mode: "manual", Value: "151", Start: &begin, End: &end, ProjectLocked: true}}
	browser.call(http.MethodPost, root+"rate-rules", update, testOrigin, http.StatusOK)
	rules := browser.call(http.MethodGet, path, nil, testOrigin, http.StatusOK)
	previous := rules.Data["default_history"].(map[string]any)[pair].([]any)
	if len(previous) != 1 || previous[0].(map[string]any)["value"] != "149" {
		t.Fatal(rules.raw)
	}
	result = browser.call(http.MethodPost, pricePath, gin.H{"amount": "151", "method": "usdt.bep20", "currency": "JPY"}, testOrigin, http.StatusOK)
	if result.Data["rate"] != "151" {
		t.Fatal(result.raw)
	}

	source := workspaceRateWrite{Revision: 2, Keys: []string{"usdt.bep20/EUR"},
		Rule: WorkspaceRateRule{Mode: "auto", Primary: "dexpaprika", Reserve: "dexpaprika"}}
	browser.call(http.MethodPost, root+"rate-rules", source, testOrigin, http.StatusBadRequest)
	source.Rule.Reserve = "kraken"
	browser.call(http.MethodPost, root+"rate-rules", source, testOrigin, http.StatusOK)
	source.Revision = 1
	source.GlobalRevision = 3
	browser.call(http.MethodPost, path, source, testOrigin, http.StatusBadRequest)
	source.Rule = WorkspaceRateRule{Mode: "adjust", Correction: "percent", Value: "25"}
	browser.call(http.MethodPost, path, source, testOrigin, http.StatusOK)
	estimated := browser.call(http.MethodPost, pricePath, gin.H{"amount": "10", "method": "usdt.bep20", "currency": "EUR"}, testOrigin, http.StatusOK)
	if estimated.Data["usd"] != "10.00" || estimated.Data["rate"] != "1.005" {
		t.Fatal(estimated.raw)
	}
	source.Revision = 3
	source.Rule = WorkspaceRateRule{Mode: "auto", Primary: "off"}
	browser.call(http.MethodPost, root+"rate-rules", source, testOrigin, http.StatusOK)
	browser.call(http.MethodPost, pricePath, gin.H{"amount": "10", "method": "usdt.bep20", "currency": "EUR"}, testOrigin, http.StatusConflict)
	clock := workspaceClockWrite{workspaceClockSettings: workspaceClockSettings{Zone: "Europe/Moscow", Currency: "KWD", DateOrder: "ymd", Separator: "-", Seconds: true}}
	browser.call(http.MethodPost, root+"clock", clock, testOrigin, http.StatusOK)
	value := browser.call(http.MethodGet, root+"clock", nil, "", http.StatusOK)
	if value.Data["settings"].(map[string]any)["currency"] != "KWD" {
		t.Fatal(value.raw)
	}
	browser.call(http.MethodPost, root+"clock", clock, testOrigin, http.StatusConflict)
}

func TestManualPriceBoundsUseExactOriginalUnits(t *testing.T) {
	b := &WorkspaceRateBounds{Minimum: "0.001", Maximum: "15.003", Low: "0.301", High: "0.310000000000000001"}
	if !b.accepts("KWD", b.High, b.Maximum) || !b.accepts("KWD", b.Low, b.Minimum) ||
		b.accepts("KWD", "0.310000000000000002", "15.003") || b.accepts("KWD", "0.305", "15.004") ||
		b.accepts("JPY", "0.305", "1") || b.accepts("KWD", "0.300999999999999999", "0.001") {
		t.Fatal("inexact price or rate bounds")
	}
	b.Minimum = "16"
	if b.accepts("KWD", b.Low, b.Minimum) {
		t.Fatal("reversed interval")
	}
}
