package telegramruntime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	chat "github.com/smisla-net/huetix/backend/gateway/checkoutsupport"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	delivery "github.com/smisla-net/huetix/backend/gateway/telegramdelivery"
	settings "github.com/smisla-net/huetix/backend/gateway/telegramsettings"
)

// Two empty, marked, isolated databases on the same local PostgreSQL 18
// fixture. Both runtimes are unprivileged. Only the final HTTP call is a spy.
func TestSupportNotificationsPostgres(t *testing.T) {
	socket := os.Getenv("HUETIX_SUPPORT_ALERTS_PG_SOCKET")
	if socket == "" {
		t.Skip("requires a disposable dual database fixture")
	}
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket {
		t.Fatal("socket path")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	open := func(name, role string) *sql.DB {
		t.Helper()
		q := url.Values{"host": {socket}, "port": {"5432"}, "sslmode": {"disable"}}
		u := url.URL{Scheme: "postgresql", User: url.User(role), Path: "/" + name, RawQuery: q.Encode()}
		db, err := sql.Open("pgx", u.String())
		must(err)
		t.Cleanup(func() { db.Close() })
		var ok bool
		must(db.QueryRowContext(ctx, `SELECT current_database()=$1 AND current_user=$2 AND current_user=session_user
   AND inet_server_addr() IS NULL AND current_setting('server_version_num')::int BETWEEN 180000 AND 189999
   AND shobj_description(d.oid,'pg_database')='huetix-test:support-alerts-v1'
   AND NOT (r.rolsuper OR r.rolinherit OR r.rolcreatedb OR r.rolcreaterole OR r.rolbypassrls OR r.rolreplication)
   AND to_regnamespace('huetix_notify') IS NULL AND to_regnamespace('huetix_m0') IS NULL AND to_regnamespace('huetix_checkout_support') IS NULL
   FROM pg_database d JOIN pg_roles r ON r.rolname=current_user WHERE d.datname=current_database()`, name, role).Scan(&ok))
		if !ok {
			t.Fatal("requires a fresh isolated fixture")
		}
		return db
	}
	admin := open("hx_alerts_fixture", "hx_alerts_owner")
	db := open("hx_alerts_fixture", "hx_alerts_runtime")
	web := open("hx_chat_fixture", "hx_chat_owner")
	inbox := open("hx_chat_fixture", "hx_chat_runtime")
	exec := func(db *sql.DB, q string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, q, args...)
		must(err)
	}
	a, b := "prj_"+strings.Repeat("a", 32), "prj_"+strings.Repeat("b", 32)
	exec(admin, `CREATE SCHEMA huetix_m0; CREATE SCHEMA huetix_notify;
 CREATE TABLE huetix_m0.projects(id text PRIMARY KEY,owner_username text NOT NULL);
 CREATE TABLE huetix_notify.capture_version(singleton boolean PRIMARY KEY, runtime_role name NOT NULL);
 INSERT INTO huetix_notify.capture_version VALUES (true,'hx_alerts_runtime');
 CREATE TABLE huetix_notify.project_bindings(project_id text,event_kind text CHECK(event_kind IN ('invoice.created','payment.confirmed')),slot smallint,destination_id text,revision bigint,PRIMARY KEY(project_id,event_kind,slot));
 CREATE TABLE huetix_notify.project_intents(project_id text,event_ref text,destination_id text,PRIMARY KEY(project_id,event_ref,destination_id));
 GRANT USAGE ON SCHEMA huetix_m0,huetix_notify TO hx_alerts_runtime;
 GRANT SELECT,UPDATE ON huetix_m0.projects TO hx_alerts_runtime;
 GRANT SELECT,INSERT,UPDATE,DELETE ON huetix_notify.project_bindings TO hx_alerts_runtime;`+delivery.SchemaSQL+strings.ReplaceAll(delivery.Grants, "{{runtime}}", "hx_alerts_runtime"))
	exec(admin, "INSERT INTO huetix_m0.projects VALUES ($1,'alice'),($2,'bob')", a, b)
	must(settings.InstallPG(ctx, admin, "hx_alerts_runtime"))
	grants, err := chat.PostgresRuntimeGrants("hx_chat_runtime")
	must(err)
	exec(web, chat.PostgresStorageDDL()+grants)
	exec(web, "INSERT INTO huetix_checkout_support.project_web_policy VALUES ($1,1,true),($2,1,true)", a, b)
	store, err := chat.NewPostgresStore(ctx, inbox)
	must(err)
	svc, err := chat.New(store, func(_ context.Context, scope chat.Scope) (chat.PaymentSummary, error) {
		if scope.Project() != a && scope.Project() != b {
			return chat.PaymentSummary{}, chat.ErrAccess
		}
		return chat.PaymentSummary{Method: "usdt.bep20", Status: chat.Waiting}, nil
	})
	must(err)
	scope, err := chat.CheckoutScope(a, strings.Repeat("A", 18))
	must(err)
	other, err := chat.CheckoutScope(b, strings.Repeat("B", 18))
	must(err)
	ticket, err := svc.Open(ctx, scope)
	must(err)
	foreign, err := svc.Open(ctx, other)
	must(err)
	key := func(i byte) string {
		var data [16]byte
		data[0] = i
		return base64.RawURLEncoding.EncodeToString(data[:])
	}
	buyer := func(i byte) {
		t.Helper()
		_, err := svc.GuestSend(ctx, scope, ticket.ID, ticket.Key, key(i), "private buyer text")
		must(err)
	}
	staff := func(i byte) {
		t.Helper()
		_, err := svc.StaffSend(ctx, scope, ticket.ID, func(_ context.Context, s chat.Scope) error {
			if s != scope {
				return chat.ErrAccess
			}
			return nil
		}, key(i), "private operator text")
		must(err)
	}
	buyer(1)
	bot := settings.Bot{Mode: settings.Global, ID: 15, Generation: 1}
	tok, err := delivery.NewToken("15:" + strings.Repeat("X", 30))
	must(err)
	runtime := func() *supportAlerts {
		rt := &Runtime{API: &owner.TelegramProjectAPI{}, db: db, owner: "alice", worker: delivery.Worker{Transport: delivery.NewTransport(), Resolve: NewResolver(db, settings.Vault{}, bot, tok)}}
		must(rt.EnableSupport(ctx, store))
		if !rt.API.SupportAvailable(ctx, a) {
			t.Fatal("missing live support capability")
		}
		return rt.support
	}
	alerts := runtime()
	dest := settings.Destination{ID: "help", ChatID: -9881, ThreadID: 7, Locale: "ru", InvoiceCreated: true, SupportMessage: true}
	k := routeKey{a, dest.ID}
	read := func() settings.Snapshot { s, err := settings.LoadOwned(ctx, db, a, "alice"); must(err); return s }
	save := func(next settings.Snapshot, err error) {
		t.Helper()
		must(err)
		tx, e := db.BeginTx(ctx, nil)
		must(e)
		defer tx.Rollback()
		must(settings.SaveOwned(ctx, tx, a, "alice", next.Revision-1, next, nil))
		must(tx.Commit())
	}
	replace := func() { t.Helper(); s := read(); save(s.Replace(s.Revision, bot, []settings.Destination{dest})) }
	replace()
	keys, err := alerts.page(ctx)
	must(err)
	if len(keys) != 0 {
		t.Fatal("unverified route selected")
	}
	s := read()
	now := time.Now()
	c, code, err := s.BeginTest(s.Revision, dest.ID, "alice", now)
	must(err)
	accepted, err := s.Accepted(c, dest.ChatID, dest.ThreadID, 123, now)
	must(err)
	save(s.Confirm(s.Revision, accepted, "alice", code.ForSyntheticMessage(), now))
	live := read().Routes[0]
	if !live.Active || live.SupportSince <= 0 || live.SupportRevision <= 0 {
		t.Fatal("activation not stamped")
	}
	keys, err = alerts.page(ctx)
	must(err)
	if len(keys) != 1 || keys[0] != k {
		t.Fatal("expected one active support route")
	}
	// The activation watermark excludes older messages. Only the first new
	// buyer message is eligible, even across a replay or a worker restart.
	route, target, err := alerts.target(ctx, db, k)
	must(err)
	pending := func(want bool) chat.Notification {
		t.Helper()
		n, ok, err := store.PendingNotification(ctx, target)
		must(err)
		if ok != want {
			t.Fatalf("pending=%t, want %t", ok, want)
		}
		return n
	}
	pending(false)
	_, err = svc.GuestSend(ctx, other, foreign.ID, foreign.Key, key(1), "foreign text")
	must(err)
	pending(false)
	buyer(2)
	buyer(2)
	buyer(3)
	n := pending(true)
	sum := sha256.Sum256([]byte(ticket.ID.String()))
	ref := fmt.Sprintf("%X", sum[:5])
	ref = ref[:5] + "-" + ref[5:]
	if n.Reference != ref || n.EditID != 0 {
		t.Fatal("reference or first card")
	}
	dest.PaymentConfirmed = true
	replace()
	if r := read().Routes[0]; r.SupportRevision != live.SupportRevision || r.SupportSince != live.SupportSince {
		t.Fatal("unrelated subscription replayed support")
	}
	var posts []int64
	result := delivery.Outcome{State: delivery.Delivered, MessageID: 73}
	spy := func(_ context.Context, r delivery.Route, token delivery.Token, reference string, at time.Time, editID int64) delivery.Outcome {
		if r != route || token != tok || reference != ref || at.IsZero() {
			t.Fatal("wrong recipient or web reference")
		}
		posts = append(posts, editID)
		return result
	}
	alerts.send = spy
	must(alerts.once(ctx))
	pending(false)
	if len(posts) != 1 || posts[0] != 0 {
		t.Fatal("first alert")
	}
	alerts = runtime()
	alerts.send = spy
	must(alerts.once(ctx))
	buyer(4)
	pending(false)
	dest.Locale = "en"
	replace()
	changed, afterSwitch, err := alerts.target(ctx, db, k)
	must(err)
	if afterSwitch != target || changed.Locale != "en" {
		t.Fatal("language change reset receipt")
	}
	route = changed
	buyer(4)
	pending(false)
	staff(5)
	staff(5)
	if pending(true).EditID != 73 {
		t.Fatal("lost receipt on restart")
	}
	// Allow the actual shared bot throttle to run. The edit must refer to
	// the original chat message, never a second send.
	time.Sleep(1050 * time.Millisecond)
	alerts.cursor = routeKey{}
	must(alerts.once(ctx))
	pending(false)
	if len(posts) != 2 || posts[1] != 73 {
		t.Fatal("expected one exact edit")
	}
	buyer(6)
	stale := pending(true)
	if stale.EditID != 0 {
		t.Fatal("follow-up requires a fresh card")
	}
	dest.SupportMessage = false
	financialRev := read().Routes[0].Revision
	replace()
	if read().Routes[0].Revision != financialRev {
		t.Fatal("support toggle invalidated a financial subscription")
	}
	// A pre-support binary decodes the settings strictly. Explicitly
	// unsubscribing all destinations must restore that exact wire shape.
	var legacy struct {
		Bot    settings.Bot
		Routes []struct {
			ID                                       string
			ChatID, ThreadID                         int64
			Locale                                   string
			InvoiceCreated, PaymentConfirmed, Active bool
			Revision                                 int64
		}
	}
	var raw []byte
	must(db.QueryRowContext(ctx, "SELECT document FROM huetix_notify.project_settings WHERE project_id=$1", a).Scan(&raw))
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	must(decoder.Decode(&legacy))
	if len(legacy.Routes) != 1 || !legacy.Routes[0].InvoiceCreated || !legacy.Routes[0].PaymentConfirmed || !legacy.Routes[0].Active || legacy.Routes[0].Revision != financialRev {
		t.Fatal("rollback changed financial delivery")
	}
	_, ok, err := alerts.claim(ctx, k, route, target, stale)
	must(err)
	if ok {
		t.Fatal("revocation raced the claim")
	}
	dest.SupportMessage = true
	replace()
	route, target, err = alerts.target(ctx, db, k)
	must(err)
	pending(false)
	if route.Revision == live.SupportRevision {
		t.Fatal("reused activation")
	}
	buyer(7)
	staff(8)
	pending(false)
	buyer(9)
	attempt := pending(true)
	claim, ok, err := alerts.claim(ctx, k, route, target, attempt)
	must(err)
	if !ok {
		t.Fatal("no claim")
	}
	_, duplicate, err := alerts.claim(ctx, k, route, target, attempt)
	must(err)
	if duplicate {
		t.Fatal("duplicate admission")
	}
	pending(false)
	must(store.FinishNotification(ctx, claim, delivery.Retry, 0, time.Second))
	pending(false)
	time.Sleep(1050 * time.Millisecond)
	pending(true)
	result = delivery.Outcome{State: delivery.Unknown, Code: "ack_unknown"}
	if _, err = alerts.process(ctx, k); err == nil || len(posts) != 3 || posts[2] != 0 {
		t.Fatal("ambiguous outcome")
	}
	pending(false)
	staff(10)
	pending(false)
	buyer(11)
	last := pending(true)
	exec(web, "UPDATE huetix_checkout_support.project_web_policy SET epoch=2,enabled=false WHERE project_id=$1", a)
	_, ok, err = alerts.claim(ctx, k, route, target, last)
	must(err)
	if ok {
		t.Fatal("web policy revocation ignored")
	}
	pending(false)
}
