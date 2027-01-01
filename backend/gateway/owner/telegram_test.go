package owner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
)

func TestTelegramOwnerRouteInput(t *testing.T) {
	var output TelegramDestinationView
	if err := json.Unmarshal([]byte(`{"id":"a","active":true}`), &output); err != nil || output.ID != "a" || !output.Active {
		t.Fatal("typed public reader rejects active", err)
	}
	var v TelegramDestinationInput
	for _, raw := range []string{`null`, `{"id":"a","id":"b"}`, `{"Active":true}`, `{"active":true}`, `{"chat_id":null}`, `{"chat_id":17}`} {
		if json.Unmarshal([]byte(raw), &v) == nil {
			t.Fatalf("invalid nested route accepted: %s", raw)
		}
	}
	if e := json.Unmarshal([]byte(`{"id":"a","chat_id":"-100123","topic_id":"7","locale":"ru","invoice_created":true}`), &v); e != nil || v.ChatID != "-100123" || v.TopicID != "7" {
		t.Fatal(v, e)
	}
}

func TestTelegramOwnerMountedPG(t *testing.T) {
	if os.Getenv("HUETIX_TELEGRAM_OWNER_FIXTURE") != "loopback-only-v1" {
		t.Skip("run marked offline PG fixture")
	}
	ctx := t.Context()
	db, e := sql.Open("pgx", "postgres://fixture_owner@127.0.0.1:5432/hx_telegram_owner?sslmode=disable")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	var marked bool
	e = db.QueryRowContext(ctx, `SELECT current_database()='hx_telegram_owner' AND inet_server_addr()='127.0.0.1'::inet AND current_user='fixture_owner'
 AND to_regnamespace('huetix_m0') IS NULL AND shobj_description(oid,'pg_database')='huetix-test:telegram-owner' FROM pg_database WHERE datname=current_database()`).Scan(&marked)
	if e != nil || !marked {
		t.Fatal("not a virgin marked offline fixture", e)
	}
	if _, e = db.Exec(SchemaSQL + `; CREATE TABLE telegram_fixture_config (project text PRIMARY KEY,revision bigint NOT NULL); CREATE TABLE telegram_fixture_test (project text NOT NULL, actor text NOT NULL, destination text NOT NULL, receipt boolean NOT NULL DEFAULT false, PRIMARY KEY(project, actor, destination));`); e != nil {
		t.Fatal(e)
	}
	const attempt = "0123456789abcdef0123456789abcdef"
	const challenge = "abcdef0123456789abcdef0123456789"
	verification := &TelegramProjectVerification{
		Prepare: func(ctx context.Context, tx *sql.Tx, project, actor string, req TelegramTestInput) (TelegramPreparedTest, error) {
			if actor != "a" || req.DestinationID != "test" {
				return TelegramPreparedTest{}, ErrTelegramProjectInvalid
			}
			if _, e := tx.ExecContext(ctx, `INSERT INTO telegram_fixture_test(project,actor,destination) VALUES($1,$2,$3)`, project, actor, req.DestinationID); e != nil {
				return TelegramPreparedTest{}, e
			}
			return TelegramPreparedTest{ChallengeID: attempt, Send: func(ctx context.Context) TelegramTestResult {
				// On a distinct DB connection: proves preparation is committed,
				// and a row lock for the project is no longer held during the send.
				tx, e := db.BeginTx(ctx, nil)
				if e != nil {
					t.Error(e)
					return TelegramTestUnknown
				}
				defer tx.Rollback()
				var id string
				if e = tx.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 FOR UPDATE NOWAIT`, project).Scan(&id); e != nil {
					t.Error("test send executed under project lock", e)
					return TelegramTestUnknown
				}
				var ok bool
				if e = tx.QueryRowContext(ctx, `UPDATE telegram_fixture_test SET receipt=true WHERE (project,actor,destination)=($1,$2,$3) RETURNING receipt`, project, actor, req.DestinationID).Scan(&ok); e != nil || !ok {
					t.Error("test send executed before reservation commit", e)
					return TelegramTestUnknown
				}
				if e = tx.Commit(); e != nil {
					t.Error(e)
					return TelegramTestUnknown
				}
				return TelegramTestAccepted
			}}, nil
		},
		Confirm: func(ctx context.Context, tx *sql.Tx, project, actor string, req TelegramConfirmInput) (TelegramProjectView, error) {
			if actor != "a" || req.ChallengeID != attempt || req.Code != challenge {
				return TelegramProjectView{}, ErrTelegramTestUnverified
			}
			var ok bool
			e := tx.QueryRowContext(ctx, `DELETE FROM telegram_fixture_test WHERE (project,actor,destination)=($1,$2,$3) AND receipt RETURNING receipt`, project, actor, req.DestinationID).Scan(&ok)
			if errors.Is(e, sql.ErrNoRows) || !ok {
				return TelegramProjectView{}, ErrTelegramTestUnverified
			}
			return TelegramProjectView{Revision: 2, BotMode: "project"}, e
		},
	}
	api := &TelegramProjectAPI{
		Verification: verification,
		Read: func(ctx context.Context, project, user string) (TelegramProjectView, error) {
			var revision int64
			e := db.QueryRowContext(ctx, `SELECT coalesce(c.revision,0) FROM huetix_m0.projects p LEFT JOIN telegram_fixture_config c ON c.project=p.id WHERE p.id=$1 AND p.owner_username=$2`, project, user).Scan(&revision)
			if errors.Is(e, sql.ErrNoRows) {
				e = ErrNotFound
			}
			return TelegramProjectView{Revision: revision, BotMode: "global", Destinations: []TelegramDestinationView{}}, e
		},
		Replace: func(ctx context.Context, tx *sql.Tx, project string, in TelegramProjectUpdate) (TelegramProjectView, error) {
			if _, e := tx.ExecContext(ctx, `INSERT INTO telegram_fixture_config(project,revision) VALUES($1,0) ON CONFLICT DO NOTHING`, project); e != nil {
				return TelegramProjectView{}, e
			}
			var r int64
			e := tx.QueryRowContext(ctx, `UPDATE telegram_fixture_config SET revision=revision+1 WHERE project=$1 AND revision=$2 RETURNING revision`, project, *in.Revision).Scan(&r)
			if errors.Is(e, sql.ErrNoRows) {
				e = ErrTelegramProjectConflict
			}
			return TelegramProjectView{Revision: r, BotMode: in.BotMode, BotConfigured: true, Destinations: []TelegramDestinationView{}}, e
		},
	}
	const pass = "fixture-only-telegram-owner"
	hash, e := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
	if e != nil {
		t.Fatal(e)
	}
	newRouter := func(cfg Config) *gin.Engine {
		s, e := New(db, cfg)
		if e != nil {
			t.Fatal(e)
		}
		m := gin.New()
		s.Mount(m)
		return m
	}
	newService := func(name string, enabled bool, settingsOnly ...bool) *gin.Engine {
		cfg := Config{Origin: testOrigin, Username: name, PasswordHash: string(hash)}
		if enabled {
			copyAPI := *api
			if len(settingsOnly) == 1 && settingsOnly[0] {
				copyAPI.Verification = nil
			}
			cfg.Telegram = &copyAPI
		}
		return newRouter(cfg)
	}
	login := func(name string, router *gin.Engine) *ownerTestBrowser {
		b := &ownerTestBrowser{t: t, router: router}
		b.csrf = b.call("POST", "/api/auth/login", gin.H{"username": name, "password": pass}, testOrigin, 200).Data["csrf_token"].(string)
		return b
	}
	a, b := login("a", newService("a", true)), login("b", newService("b", true))
	id := a.call("POST", "/api/admin/projects", gin.H{"name": "A"}, testOrigin, 201).Data["project_id"].(string)
	dest := "/api/admin/projects/" + id + "/telegram"
	data := gin.H{"expected_revision": 0, "bot_mode": "global", "destinations": []TelegramDestinationInput{}}
	b.call("GET", dest, nil, "", 404)
	b.call("PUT", dest, data, testOrigin, 404)
	a.call("GET", dest+"?other=x", nil, "", 400)
	anon := &ownerTestBrowser{t: t, router: a.router}
	anon.call("GET", dest, nil, "", 403)
	noCSRF := *a
	noCSRF.csrf = ""
	noCSRF.call("PUT", dest, data, testOrigin, 403)
	a.call("PUT", dest, data, "https://untrusted.example.org", 403)
	body := json.RawMessage(`{"expected_revision":0,"bot_mode":"global","destinations":[{"id":"a","id":"b"}]}`)
	a.call("PUT", dest, body, testOrigin, 400)
	tok := "123456:" + strings.Repeat("x", 35)
	created := a.call("PUT", dest, gin.H{"expected_revision": 0, "bot_mode": "project", "bot_token": tok, "destinations": []TelegramDestinationInput{}}, testOrigin, 200)
	if created.Data["revision"] != float64(1) || strings.Contains(created.raw, tok) {
		t.Fatal("incorrect revision or token returned")
	}
	got := a.call("GET", dest, nil, "", 200)
	if got.Data["revision"] != float64(1) || strings.Contains(got.raw, tok) {
		t.Fatal("not persisted by owner tx or token returned")
	}
	advertises := func(browser *ownerTestBrowser, origin string, code int, wanted string) string {
		t.Helper()
		w := httptest.NewRecorder()
		browser.router.ServeHTTP(w, browser.request(http.MethodGet, dest, nil, origin))
		h := w.Header().Values(telegramVerificationCapabilityHeader)
		if w.Code != code || (wanted == "" && len(h) != 0) || (wanted != "" && (len(h) != 1 || h[0] != wanted)) ||
			w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Access-Control-Expose-Headers") != "" ||
			w.Header().Get(telegramSettingsStateHeader) != "" {
			t.Fatal("verification option leaked, changed or was missing")
		}
		return w.Body.String()
	}
	without := login("a", newService("a", true, true))
	if advertises(a, "", 200, "available") != advertises(without, "", 200, "") {
		t.Fatal("capability flags changed the settings contract")
	}
	advertises(b, "", 404, "")
	advertises(anon, "", 403, "")
	advertises(&noCSRF, "", 403, "")
	advertises(a, "https://untrusted.example.org", 403, "")
	stale := a.call("PUT", dest, data, testOrigin, 409)
	if stale.Error.Code != "telegram_revision_conflict" {
		t.Fatal("conflict incorrectly exposed")
	}
	testInput := gin.H{"expected_revision": 1, "destination_id": "test"}
	b.call("POST", dest+"/test", testInput, testOrigin, 404)
	noCSRF.call("POST", dest+"/test", testInput, testOrigin, 403)
	sent := a.call("POST", dest+"/test", testInput, testOrigin, 200)
	if sent.Data["state"] != "accepted" || sent.Data["challenge_id"] != attempt || strings.Contains(sent.raw, challenge) {
		t.Fatal("unsafe or unverified test response")
	}
	request := gin.H{"expected_revision": 1, "destination_id": "test", "challenge_id": attempt, "code": challenge}
	for _, extra := range []string{
		"", `,"destination_id":null`, `,"destination_id":17`, `,"destination_id":""`,
		`,"destination_id":"Test"`, `,"destination_id":" test"`, `,"destination_id":"test/b"`,
		`,"Destination_ID":"test"`, `,"destination_id":"test","destination_id":"other"`,
		`,"destination_id":"test","actor":"b"`, `,"destination_id":"test","project_id":"override"`,
	} {
		raw := json.RawMessage(`{"expected_revision":1,"challenge_id":"` + attempt + `","code":"` + challenge + `"` + extra + `}`)
		a.call("POST", dest+"/confirm", raw, testOrigin, 400)
	}
	wrongTarget := gin.H{"expected_revision": 1, "destination_id": "other", "challenge_id": attempt, "code": challenge}
	mismatch := a.call("POST", dest+"/confirm", wrongTarget, testOrigin, 409)
	if mismatch.Error.Code != "telegram_test_unverified" {
		t.Fatal("wrong topic route receipt was not rejected")
	}
	noCSRF.call("POST", dest+"/confirm", request, testOrigin, 403)
	b.call("POST", dest+"/confirm", request, testOrigin, 404)
	a.call("POST", dest+"/confirm", request, testOrigin, 200)
	failed := a.call("POST", dest+"/confirm", request, testOrigin, 409)
	if failed.Error.Code != "telegram_test_unverified" {
		t.Fatal("test replay accepted")
	}
	disabled := newService("a", false)
	h := httptest.NewRecorder()
	disabled.ServeHTTP(h, httptest.NewRequest(http.MethodGet, testOrigin+dest, nil))
	if h.Code != 404 {
		t.Fatal("OFF route present")
	}
	for _, state := range []TelegramSettingsState{TelegramSettingsDisabled, TelegramSettingsUnavailable} {
		dormant := func(name string) *ownerTestBrowser {
			return login(name, newRouter(Config{Origin: testOrigin, Username: name, PasswordHash: string(hash),
				TelegramSettingsState: state}))
		}
		dormantA, dormantB := dormant("a"), dormant("b")
		dark := &ownerTestBrowser{t: t, router: dormantA.router}
		noProof := *dormantA
		noProof.csrf = ""
		for _, tc := range []struct {
			b                 *ownerTestBrowser
			method, path, src string
			body              any
			want              string
		}{
			{dormantA, "GET", dest, "", nil, string(state)},
			{dormantB, "GET", dest, "", nil, ""},
			{dark, "GET", dest, "", nil, ""},
			{&noProof, "GET", dest, "", nil, ""},
			{dormantA, "GET", dest, "https://untrusted.example.org", nil, ""},
			{dormantA, "GET", dest + "?other=x", "", nil, ""},
			{dormantA, "GET", dest, testOrigin, data, ""},
			{dormantA, "PUT", dest, testOrigin, data, ""},
			{dormantA, "POST", dest + "/test", testOrigin, testInput, ""},
		} {
			w := httptest.NewRecorder()
			tc.b.router.ServeHTTP(w, tc.b.request(tc.method, tc.path, tc.body, tc.src))
			values := w.Header().Values(telegramSettingsStateHeader)
			if w.Code != 404 || w.Header().Get(telegramVerificationCapabilityHeader) != "" ||
				(tc.want != "" && (len(values) != 1 || values[0] != tc.want || w.Body.Len() != 0 ||
					w.Header().Get("Cache-Control") != "no-store")) || (tc.want == "" && len(values) != 0) {
				t.Fatal("non-eligible Telegram read exposed a startup state or action")
			}
		}
	}
}
