package owner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/crypto/bcrypt"
)

func TestWorkspaceTelegramDeliveryMountedPostgres(t *testing.T) {
	ctx := t.Context()
	db := isolatedDashboardPostgres(t, ctx)
	seed := SchemaSQL + `
CREATE SCHEMA huetix_coss;
CREATE SCHEMA huetix_utxo;
CREATE TABLE huetix_m0.orders (project_id text, trade_id text, created_at timestamptz, status text);
CREATE TABLE huetix_utxo.invoices (project_id text, trade_id text, created_at timestamptz);
CREATE TABLE huetix_utxo.callback_outbox (trade_id text);
CREATE TABLE huetix_utxo.cursor (network text, incident boolean, checked_at timestamptz);
` + strings.ReplaceAll(WorkspaceSchema+FactorSchema, "TO huetix_runtime", "TO CURRENT_USER")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(seed)

	const password = "synthetic-telegram-password"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	box, err := botCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	login := func(user string) ownerTestBrowser {
		t.Helper()
		svc, err := New(db, Config{Origin: testOrigin, Username: user, PasswordHash: string(hash), Sources: &NetworkSources{Key: key}})
		if err != nil {
			t.Fatal(err)
		}
		router := gin.New()
		svc.Mount(router)
		browser := ownerTestBrowser{t: t, router: router}
		browser.csrf = browser.call(http.MethodPost, "/api/auth/login", gin.H{"username": user, "password": password}, testOrigin, 200).Data["csrf_token"].(string)
		return browser
	}

	type message struct {
		Path  string
		Chat  string `json:"chat_id"`
		Topic int    `json:"message_thread_id"`
		Text  string `json:"text"`
	}
	var sends []message
	var rejectChat string
	var onSend func(*http.Request)
	client := &http.Client{Transport: probeTransport(func(r *http.Request) (*http.Response, error) {
		msg := message{Path: r.URL.Path}
		if r.URL.Host != "api.telegram.org" || r.Method != http.MethodPost ||
			!strings.HasSuffix(msg.Path, "/sendMessage") || json.NewDecoder(r.Body).Decode(&msg) != nil {
			t.Fatal("unexpected Bot API request")
		}
		if onSend != nil {
			onSend(r)
		}
		sends = append(sends, msg)
		body := `{"ok":true}`
		if msg.Chat == rejectChat {
			body = `{"ok":false}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	previous := workspaceBot
	workspaceBot = client
	t.Cleanup(func() { workspaceBot = previous })
	const prefix = "/api/admin/workspace/"
	const shopAdmin = "shop-owner"
	a, b := login(shopAdmin), login("other-owner")
	project := a.call(http.MethodPost, "/api/admin/projects", gin.H{"name": "Shop"}, testOrigin, 201).Data["project_id"].(string)
	foreign := b.call(http.MethodPost, "/api/admin/projects", gin.H{"name": "Other"}, testOrigin, 201).Data["project_id"].(string)
	exec(`INSERT INTO huetix_m0.orders VALUES($1,'old',clock_timestamp()-interval '1 minute','paid')`, project)
	projectRoute := prefix + "projects/" + project + "/telegram"

	projectToken := "123456:" + strings.Repeat("a", 32)
	alertToken := "654321:" + strings.Repeat("b", 32)
	projectConfig := workspacePrefs{
		ChannelOptions: ChannelOptions{Topic: "17", Locale: "en", Recipients: []string{"222"}},
		Enabled:        true, Chat: "-100111", Created: true, Paid: true, Token: projectToken,
	}
	anonymous := ownerTestBrowser{t: t, router: a.router}
	anonymous.call(http.MethodPost, projectRoute, projectConfig, testOrigin, 403)
	b.call(http.MethodPost, projectRoute, projectConfig, testOrigin, 404)
	if len(sends) != 0 {
		t.Fatal("denied owner request caused a Telegram send")
	}
	config := a.call(http.MethodPost, projectRoute, projectConfig, testOrigin, 200)
	if config.Data["configured"] != true || strings.Contains(config.raw, projectToken) {
		t.Fatal("project settings response has incorrect credential state")
	}
	if len(sends) != 2 || sends[0].Chat != "-100111" || sends[0].Topic != 17 ||
		sends[1].Chat != "222" || sends[1].Topic != 0 ||
		sends[0].Text != "Huetix · Notification channel test" || sends[1].Text != sends[0].Text {
		t.Fatal("project verification did not use the saved primary topic and independent recipient")
	}

	alerts := workspacePrefs{
		ChannelOptions: ChannelOptions{Topic: "49", Locale: "zh", Delay: 5, Down: true, Partial: true, Restored: true, Recipients: []string{"444"}},
		Enabled:        true, Chat: "-100333", Token: alertToken,
	}
	a.call(http.MethodPost, prefix+"alerts", alerts, testOrigin, 200)
	if len(sends) != 4 || sends[2].Text != "Huetix · 通知频道测试" || sends[3].Text != sends[2].Text {
		t.Fatal("channel verification did not use the configured locale")
	}
	sends = nil
	probePath := prefix + "alerts/test"
	anonymous.call(http.MethodPost, probePath, gin.H{"revision": 1}, testOrigin, 403)
	noCSRF := a
	noCSRF.csrf = ""
	noCSRF.call(http.MethodPost, probePath, gin.H{"revision": 1}, testOrigin, 403)
	a.call(http.MethodPost, probePath, gin.H{"revision": 1, "chat": "222"}, testOrigin, 400)
	restarted := login(shopAdmin)
	if got := restarted.call(http.MethodPost, probePath, gin.H{"revision": 2}, testOrigin, 409); got.Error.Code != "channel_changed" {
		t.Fatal("stale operator probe did not report channel change")
	}
	if len(sends) != 0 {
		t.Fatal("rejected operator probe caused a Telegram send")
	}
	if got := a.call(http.MethodPost, probePath, gin.H{"revision": 1}, testOrigin, 200); got.Data["accepted"] != true {
		t.Fatal("operator probe did not acknowledge the Bot API result")
	}
	if len(sends) != 1 || sends[0].Chat != alerts.Chat || sends[0].Topic != 49 ||
		sends[0].Path != "/bot"+alertToken+"/sendMessage" || sends[0].Text != "Huetix · 通知频道测试" {
		t.Fatal("operator probe escaped the saved primary installation destination")
	}
	a.call(http.MethodPost, probePath, gin.H{"revision": 1}, testOrigin, 429)

	states := map[string]string{"bsc": "ready", "ton": "partial", "tron": "missing"}
	check := func(_ context.Context, network string) (string, error) {
		if state, ok := states[network]; ok {
			return state, nil
		}
		return "", errors.New("synthetic readiness check failure")
	}
	poll := func() { checkDutyAlerts(ctx, db, box, client, check) }
	expectAlerts := func(want ...string) {
		t.Helper()
		if len(sends) != len(want) {
			t.Fatalf("got %d duty messages, want %d (%v)", len(sends), len(want), want)
		}
		for i, msg := range sends {
			if msg.Chat != alerts.Chat || msg.Topic != 49 || msg.Path != "/bot"+alertToken+"/sendMessage" || msg.Text != want[i] {
				t.Fatalf("unexpected automatic duty message at index %d", i)
			}
		}
		sends = nil
	}
	age := func(rev int, network string) {
		t.Helper()
		exec(`UPDATE huetix_coss.duty SET since=clock_timestamp()-interval '6 minutes' WHERE revision=$1 AND network=$2`, rev, network)
	}

	sends = nil
	poll()
	// TON has one partial observation, then no further observations until
	// recovery. Its old timestamp alone cannot establish an incident.
	states["ton"] = "missing"
	age(1, "ton")
	states["bsc"] = "unavailable"
	poll()
	states["bsc"] = "partial"
	poll()
	states["bsc"], states["ton"] = "ready", "ready"
	poll()
	poll()
	expectAlerts()

	states["bsc"] = "partial"
	poll()
	expectAlerts()
	age(1, "bsc")
	onSend = func(r *http.Request) {
		deadline, ok := r.Context().Deadline()
		if !ok || time.Until(deadline) > 7*time.Second {
			t.Fatal("automatic Telegram send had no short deadline")
		}
		var rev int64
		err := db.QueryRowContext(ctx, `SELECT revision FROM huetix_coss.preferences
 WHERE scope='' AND section='alerts' FOR UPDATE NOWAIT`).Scan(&rev)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Fatalf("expected channel replacement to wait for the send, got %v", err)
		}
		if err := db.QueryRowContext(ctx, `SELECT revision FROM huetix_coss.preferences
 WHERE scope=$1 AND section='telegram' FOR UPDATE NOWAIT`, project).Scan(&rev); err != nil {
			t.Fatalf("automatic send locked a project preference: %v", err)
		}
	}
	poll()
	onSend = nil
	poll()
	expectAlerts("Huetix · BSC · 部分可用")

	states["bsc"] = "unavailable"
	poll()
	expectAlerts()
	age(1, "bsc")
	rejectChat = alerts.Chat
	poll()
	expectAlerts("Huetix · BSC · 不可用")
	rejectChat = ""
	poll()
	poll()
	expectAlerts("Huetix · BSC · 不可用")

	states["bsc"] = "partial"
	poll()
	expectAlerts()
	age(1, "bsc")
	poll()
	poll()
	expectAlerts("Huetix · BSC · 部分可用")

	// A new degraded stage before its own delay still belongs to the
	// incident already reported above.
	states["bsc"] = "unavailable"
	poll()
	expectAlerts()
	states["bsc"] = "ready"
	rejectChat = alerts.Chat
	poll()
	expectAlerts("Huetix · BSC · 已恢复")
	rejectChat = ""
	restartedBox, err := botCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	checkDutyAlerts(ctx, db, restartedBox, client, check)
	poll()
	expectAlerts("Huetix · BSC · 已恢复")

	status := a.call(http.MethodGet, prefix+"alerts", nil, testOrigin, 200)
	incidents, ok := status.Data["incidents"].([]any)
	if !ok || len(incidents) != 2 {
		t.Fatal("operator settings did not return only observed networks")
	}
	incident := incidents[0].(map[string]any)
	if incident["network"] != "bsc" || incident["state"] != "ready" || incident["sent"] == nil {
		t.Fatal("operator settings did not reflect recovery delivery")
	}
	incident = incidents[1].(map[string]any)
	if incident["network"] != "ton" || incident["state"] != "ready" || incident["sent"] != nil {
		t.Fatal("operator settings recorded delivery for a single partial observation without confirmation")
	}

	// The mounted worker uses source readiness for four networks and actual
	// PostgreSQL cursor freshness and incidents for the two UTXO networks.
	states["tron"], states["ethereum"] = "ready", "ready"
	exec(`INSERT INTO huetix_utxo.cursor VALUES ('bitcoin:main',false,clock_timestamp()),('litecoin:main',false,clock_timestamp())`)
	poll()
	expectAlerts()
	states["bsc"], states["ton"], states["tron"], states["ethereum"] = "unavailable", "partial", "unavailable", "partial"
	exec(`UPDATE huetix_utxo.cursor SET incident=(network='bitcoin:main'), checked_at=clock_timestamp()-interval '5 minutes'`)
	poll()
	expectAlerts()
	for _, network := range []string{"bsc", "ton", "tron", "ethereum", "bitcoin", "litecoin"} {
		age(1, network)
	}
	poll()
	poll()
	expectAlerts("Huetix · BSC · 不可用", "Huetix · TON · 部分可用", "Huetix · TRON · 不可用",
		"Huetix · ETHEREUM · 部分可用", "Huetix · BITCOIN · 不可用", "Huetix · LITECOIN · 部分可用")
	states["bsc"], states["ton"], states["tron"], states["ethereum"] = "ready", "ready", "ready", "ready"
	exec(`UPDATE huetix_utxo.cursor SET incident=false,checked_at=clock_timestamp()`)
	poll()
	poll()
	expectAlerts("Huetix · BSC · 已恢复", "Huetix · TON · 已恢复", "Huetix · TRON · 已恢复",
		"Huetix · ETHEREUM · 已恢复", "Huetix · BITCOIN · 已恢复", "Huetix · LITECOIN · 已恢复")

	const alertsPath = prefix + "alerts"
	alerts.Revision = 1
	alerts.Down, alerts.Partial, alerts.Locale = false, false, "en"
	a.call(http.MethodPost, alertsPath, alerts, testOrigin, 200)
	sends = nil
	poll()
	expectAlerts()
	states["bsc"] = "unavailable"
	poll()
	age(2, "bsc")
	poll()
	expectAlerts()
	states["bsc"] = "partial"
	poll()
	expectAlerts()
	states["bsc"] = "ready"
	poll()
	poll()
	expectAlerts("Huetix · BSC · Service restored")

	states["bsc"] = "unavailable"
	poll()
	age(2, "bsc")
	poll()
	expectAlerts()
	states["bsc"] = "ready"
	checkDutyAlerts(ctx, db, box, client, func(ctx context.Context, network string) (string, error) {
		if network == "bsc" {
			// Replace the destination after the worker reads revision 2
			// and before it attempts to send the eligible recovery.
			alerts.Revision, alerts.Chat = 2, "-100777"
			a.call(http.MethodPost, alertsPath, alerts, testOrigin, 200)
			sends = nil // the settings request verified the new destination
		}
		return check(ctx, network)
	})
	expectAlerts()
	poll()
	expectAlerts()

	alerts.Revision, alerts.Delay = 3, 0
	a.call(http.MethodPost, alertsPath, alerts, testOrigin, 200)
	sends = nil
	states["bsc"] = "partial"
	poll()
	expectAlerts()
	states["bsc"] = "ready"
	poll()
	poll()
	expectAlerts("Huetix · BSC · Service restored")

	sends = nil
	rejectChat = "222"
	exec(`INSERT INTO huetix_m0.orders VALUES($1,'new',clock_timestamp(),'waiting'),($2,'foreign',clock_timestamp(),'paid')`, project, foreign)
	deliverNotificationBatch(ctx, db, box, client)
	want := []message{
		{Path: "/bot" + projectToken + "/sendMessage", Chat: "-100111", Topic: 17, Text: "Huetix · Invoice created · new"},
		{Path: "/bot" + projectToken + "/sendMessage", Chat: "222", Text: "Huetix · Invoice created · new"},
	}
	if len(sends) != len(want) || !slices.Contains(sends, want[0]) || !slices.Contains(sends, want[1]) {
		t.Fatal("created invoice did not reach exactly this project's destinations")
	}
	sends = nil
	deliverNotificationBatch(ctx, db, box, client)
	if len(sends) != 0 {
		t.Fatal("worker replayed a delivered or deferred notification")
	}
	rejectChat = ""
	exec(`UPDATE huetix_coss.telegram_queue SET due=clock_timestamp() WHERE target='222' AND sent IS NULL`)
	exec(`UPDATE huetix_m0.orders SET status='paid' WHERE trade_id='new'`)
	deliverNotificationBatch(ctx, db, box, client)
	want[0].Text, want[1].Text = "Huetix · Payment confirmed · new", "Huetix · Payment confirmed · new"
	retry := message{Path: want[1].Path, Chat: "222", Text: "Huetix · Invoice created · new"}
	if len(sends) != 3 || !slices.Contains(sends, retry) || !slices.Contains(sends, want[0]) || !slices.Contains(sends, want[1]) {
		t.Fatal("worker did not recover the deferred recipient and deliver both paid events")
	}
	got := a.call(http.MethodGet, projectRoute, nil, testOrigin, 200)
	if got.Data["delivered"] != float64(4) || got.Data["failed"] != float64(0) || strings.Contains(got.raw, projectToken) {
		t.Fatal("owner settings do not reflect delivery receipts for the current revision")
	}

	// Leave an attempt outstanding on the old destination before changing
	// the channel, then make that attempt due during the new revision.
	rejectChat = "-100111"
	exec(`INSERT INTO huetix_m0.orders VALUES($1,'before-replacement',clock_timestamp(),'waiting')`, project)
	deliverNotificationBatch(ctx, db, box, client)
	projectConfig.Revision = 1
	projectConfig.Paused = true
	projectConfig.Chat = "-100555"
	projectConfig.Recipients = nil
	sends = nil
	a.call(http.MethodPost, projectRoute, projectConfig, testOrigin, 200)
	exec(`INSERT INTO huetix_m0.orders VALUES($1,'paused',clock_timestamp(),'paid')`, project)
	deliverNotificationBatch(ctx, db, box, client)
	if len(sends) != 0 {
		t.Fatal("paused replacement caused a Telegram send")
	}
	projectConfig.Revision = 2
	projectConfig.Paused = false
	projectConfig.Token = ""
	a.call(http.MethodPost, projectRoute, projectConfig, testOrigin, 200)
	rejectChat = ""
	exec(`UPDATE huetix_coss.telegram_queue SET due=clock_timestamp() WHERE trade='before-replacement' AND sent IS NULL`)
	exec(`INSERT INTO huetix_m0.orders VALUES($1,'after-replacement',clock_timestamp(),'waiting')`, project)
	sends = nil
	deliverNotificationBatch(ctx, db, box, client)
	if len(sends) != 1 || sends[0].Chat != projectConfig.Chat || sends[0].Topic != 17 ||
		sends[0].Text != "Huetix · Invoice created · after-replacement" {
		t.Fatal("replacement did not isolate new events from old queued delivery")
	}
}
