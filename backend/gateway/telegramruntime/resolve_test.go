package telegramruntime

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway/telegramdelivery"
	"github.com/smisla-net/huetix/backend/gateway/telegramsettings"
)

func TestResolverOffAndMalformedRequest(t *testing.T) {
	resolve := NewResolver(nil, telegramsettings.Vault{}, telegramsettings.Bot{}, telegramdelivery.Token{})
	id := telegramdelivery.Identity{ProjectID: "prj_" + strings.Repeat("a", 32), DestinationID: "sales", Kind: telegramsettings.PaymentConfirmed, Revision: 1}
	for _, bad := range []telegramdelivery.Identity{{}, {ProjectID: id.ProjectID, DestinationID: id.DestinationID, Revision: 1, Kind: "admin.incident"}} {
		if _, _, err := resolve(context.Background(), bad); !errors.Is(err, telegramdelivery.ErrRevoked) {
			t.Fatal("invalid route was not blocked")
		}
	}
	if _, _, err := resolve(context.Background(), id); !errors.Is(err, telegramdelivery.ErrConfig) {
		t.Fatal("database outage is not a revocation")
	}
}

func TestResolverPostgresScope(t *testing.T) {
	dsn := os.Getenv("HUETIX_TELEGRAM_RESOLVER_TEST_DSN")
	if dsn == "" {
		t.Skip("set isolated PostgreSQL DSN for the resolver contract")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("invalid disposable connection")
	}
	defer db.Close()
	var fresh bool
	if err = db.QueryRowContext(ctx, `SELECT current_database()='huetix_telegram_resolver_disposable' AND to_regnamespace('huetix_notify') IS NULL AND to_regnamespace('huetix_m0') IS NULL`).Scan(&fresh); err != nil || !fresh {
		t.Fatal("requires fresh designated test database")
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	// These are contracts for read queries. The stock migration/HTTP capture
	// verification belongs to the complete feature composition, not this test.
	exec(`CREATE SCHEMA huetix_m0; CREATE SCHEMA huetix_notify;
 CREATE TABLE huetix_m0.projects(id text PRIMARY KEY);
 CREATE TABLE huetix_notify.project_settings(project_id text PRIMARY KEY,revision bigint,document jsonb);
 CREATE TABLE huetix_notify.project_bot_secret(project_id text PRIMARY KEY,bot_id bigint,generation bigint,sealed bytea);
 CREATE TABLE huetix_notify.project_bindings(project_id text,event_kind text,slot smallint,destination_id text,revision bigint)`)
	a, b, c := "prj_"+strings.Repeat("a", 32), "prj_"+strings.Repeat("b", 32), "prj_"+strings.Repeat("c", 32)
	for _, p := range []string{a, b, c} {
		exec(`INSERT INTO huetix_m0.projects VALUES($1)`, p)
	}
	route := func(chat int64, allowed bool, rev int64) telegramsettings.Route {
		return telegramsettings.Route{
			Destination: telegramsettings.Destination{ID: "sales", ChatID: chat, ThreadID: 3, Locale: "ru", InvoiceCreated: true, PaymentConfirmed: allowed},
			Active:      true, Revision: rev,
		}
	}
	setting := func(p string, bot telegramsettings.Bot, r telegramsettings.Route, aggregate int64) {
		t.Helper()
		data, err := json.Marshal(struct {
			Bot    telegramsettings.Bot
			Routes []telegramsettings.Route
		}{bot, []telegramsettings.Route{r}})
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO huetix_notify.project_settings VALUES($1,$2,$3::jsonb)
  ON CONFLICT(project_id) DO UPDATE SET revision=excluded.revision,document=excluded.document`, p, aggregate, string(data))
	}
	bind := func(p string, kind string, revision int64) {
		exec(`INSERT INTO huetix_notify.project_bindings VALUES($1,$2,1,'sales',$3)`, p, kind, revision)
	}
	kind := telegramsettings.PaymentConfirmed
	wa := telegramdelivery.Identity{ProjectID: a, Kind: kind, DestinationID: "sales", Revision: 2}
	wb, wc := wa, wa
	wb.ProjectID = b
	wc.ProjectID = c
	global := telegramsettings.Bot{Mode: telegramsettings.Global, ID: 15, Generation: 7}
	globalToken, err := telegramdelivery.NewToken("15:" + strings.Repeat("G", 30))
	if err != nil {
		t.Fatal("fixture")
	}
	vault, err := telegramsettings.NewVault(bytes.Repeat([]byte{4}, 32))
	if err != nil {
		t.Fatal("fixture")
	}
	aCred := []byte("27:" + strings.Repeat("D", 30))
	projectBot, sealedA, err := vault.Seal(a, 1, aCred)
	if err != nil {
		t.Fatal("fixture")
	}
	defer clear(aCred)
	aToken, err := telegramdelivery.NewToken(string(aCred))
	if err != nil {
		t.Fatal("fixture")
	}
	_, sealedC, err := vault.Seal(c, 1, []byte("27:"+strings.Repeat("F", 30)))
	if err != nil {
		t.Fatal("fixture")
	}

	// Aggregate revisions differ; only the active intended destination revision
	// matches. The identically named destinations in A and B are not aliases.
	setting(a, projectBot, route(-100111, true, 2), 9)
	setting(b, global, route(-100222, true, 2), 8)
	setting(c, projectBot, route(-100333, true, 2), 4)
	exec(`INSERT INTO huetix_notify.project_bot_secret VALUES($1,$2,$3,$4)`, a, projectBot.ID, projectBot.Generation, sealedA)
	exec(`INSERT INTO huetix_notify.project_bot_secret VALUES($1,$2,$3,$4)`, c, projectBot.ID, projectBot.Generation, sealedC)
	for _, p := range []string{a, b, c} {
		bind(p, kind, 2)
	}

	resolve := NewResolver(db, vault, global, globalToken)
	good := func(resolver telegramdelivery.ResolveFunc, id telegramdelivery.Identity, bot telegramsettings.Bot, token telegramdelivery.Token, chat int64) {
		t.Helper()
		r, k, err := resolver(ctx, id)
		if err != nil || k != token || r.Identity != id || r.ChatID != chat || r.ThreadID != 3 || r.Locale != "ru" || r.BotID != bot.ID || r.BotMode != bot.Mode || r.CredentialGeneration != bot.Generation {
			t.Fatal("resolved route or credential not exact")
		}
	}
	deny := func(resolver telegramdelivery.ResolveFunc, id telegramdelivery.Identity, want error) {
		t.Helper()
		r, k, err := resolver(ctx, id)
		if !errors.Is(err, want) || r != (telegramdelivery.Route{}) || k != (telegramdelivery.Token{}) {
			t.Fatal("unexpected route, credential, or failure category")
		}
	}
	good(resolve, wa, projectBot, aToken, -100111)
	good(resolve, wb, global, globalToken, -100222)
	stale := wa
	stale.Revision = 9
	deny(resolve, stale, telegramdelivery.ErrRevoked)
	missing := wa
	missing.ProjectID = "prj_" + strings.Repeat("f", 32)
	deny(resolve, missing, telegramdelivery.ErrRevoked)
	pending := wb
	pending.Kind = telegramsettings.InvoiceCreated
	deny(resolve, pending, telegramdelivery.ErrRevoked) // settings yes, current projection absent
	setting(b, global, route(-100222, false, 2), 9)
	deny(resolve, wb, telegramdelivery.ErrRevoked) // current DTO mute wins even with stale projection left behind
	setting(b, global, route(-100222, true, 2), 9)
	other := global
	other.Generation++
	deny(NewResolver(db, vault, other, globalToken), wb, telegramdelivery.ErrRevoked)
	deny(NewResolver(db, vault, global, telegramdelivery.Token{}), wb, telegramdelivery.ErrConfig)
	deny(NewResolver(db, telegramsettings.Vault{}, global, globalToken), wa, telegramdelivery.ErrConfig) // must not substitute global token

	// Move an otherwise structurally valid ciphertext from C to A. Same bot
	// identity and generation; tenant AAD prevents use even with both owners set.
	exec(`UPDATE huetix_notify.project_bot_secret SET sealed=$1 WHERE project_id=$2`, sealedC, a)
	deny(resolve, wa, telegramdelivery.ErrConfig)
	good(resolve, wb, global, globalToken, -100222)
	exec(`DELETE FROM huetix_notify.project_bot_secret WHERE project_id=$1`, a)
	deny(resolve, wa, telegramdelivery.ErrConfig)
	exec(`DELETE FROM huetix_notify.project_bindings WHERE project_id=$1`, c)
	deny(resolve, wc, telegramdelivery.ErrRevoked)

	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	deny(resolve, wb, telegramdelivery.ErrConfig)
}
