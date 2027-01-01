package owner

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/linkv2"
	"golang.org/x/crypto/bcrypt"
)

func TestLinkQuoteTicketAuthenticity(t *testing.T) {
	const project = "prj_11111111111111111111111111111111"
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	svc := Service{config: Config{Origin: testOrigin, Username: "fixture-owner"}, csrfKey: [32]byte{71, 24}}
	quote := linkv2.Quote{Currency: "KWD", Amount: "3.011", Minor: "3011", Scale: 3, Rate: "0.3011", Method: "usdt.bep20",
		USD: "10.05", USDPrice: "1.005", Source: "fixture", Observed: now.Format(time.RFC3339Nano)}
	expires := now.Add(30 * time.Second)
	ticket, err := svc.signLinkQuote(project, quote, now, expires)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := svc.verifyLinkQuoteAt(project, ticket, now)
	if err != nil || verified != quote {
		t.Fatal(verified, err)
	}
	token, signature, _ := strings.Cut(ticket, ".")
	payload, _ := base64.RawURLEncoding.DecodeString(token)
	payload = []byte(strings.Replace(string(payload), `"usd":"10.05"`, `"usd":"10.06"`, 1))
	changed := base64.RawURLEncoding.EncodeToString(payload) + "." + signature
	for _, bad := range []struct {
		scope, ticket string
		instant       time.Time
	}{
		{"", ticket, now},
		{project, changed, now},
		{project, ticket, expires},
		{project, token + ".\n" + signature, now},
		{project, strings.Repeat("A", linkQuoteTicketLimit+1), now},
	} {
		if _, err := svc.verifyLinkQuoteAt(bad.scope, bad.ticket, bad.instant); !errors.Is(err, linkv2.ErrQuote) {
			t.Fatal("wrong rejection", err)
		}
	}
	svc.config.Username = "another-owner"
	if _, err := svc.verifyLinkQuoteAt(project, ticket, now); !errors.Is(err, linkv2.ErrQuote) {
		t.Fatal("cross-owner ticket verified", err)
	}
	quote.Minor = "30110"
	if _, err := svc.signLinkQuote(project, quote, now, expires); !errors.Is(err, linkv2.ErrQuote) {
		t.Fatal("incorrect original amount was signed", err)
	}
}

func TestLinkQuoteTicketMountedPostgres(t *testing.T) {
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
	hash, err := bcrypt.GenerateFromPassword([]byte("quote-fixture-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	observed := now.Add(-4 * time.Minute)
	market := map[string]MarketRate{
		"usdt.bep20":     {Rate: "1.005", Source: "coinbase-fixture", Observed: observed},
		"usdt.bep20/JPY": {Rate: "150", Source: "coinbase-fixture/fx", Observed: now},
	}
	svc, err := New(db, Config{Origin: testOrigin, Username: "fixture-owner", PasswordHash: string(hash),
		Sources: &NetworkSources{Key: make([]byte, 32), Market: func(context.Context) map[string]MarketRate { return market }}})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	svc.Mount(router)
	browser := ownerTestBrowser{t: t, router: router}
	const root = "/api/admin/workspace/"
	input := gin.H{"method": "usdt.bep20", "currency": "JPY", "amount": "150", "for_link": true}
	browser.call(http.MethodPost, root+"invoice-price", input, testOrigin, http.StatusForbidden)
	login := browser.call(http.MethodPost, "/api/auth/login", gin.H{"username": "fixture-owner", "password": "quote-fixture-password"}, testOrigin, http.StatusOK)
	browser.csrf = login.Data["csrf_token"].(string)
	project := browser.call(http.MethodPost, "/api/admin/projects", gin.H{"name": "Quote fixture"}, testOrigin, http.StatusCreated).Data["project_id"].(string)
	offer := browser.call(http.MethodPost, root+"projects/"+project+"/invoice-price", input, testOrigin, http.StatusOK)
	ticket := offer.Data["ticket"].(string)
	q, err := svc.VerifyLinkQuote(project, ticket)
	if err != nil || q.Amount != "150" || q.Minor != "150" || q.Scale != 0 || q.Currency != "JPY" || q.Rate != "150" || q.USD != "1.01" || q.USDPrice != "1.005" {
		t.Fatal(q, err)
	}
	token, _, _ := strings.Cut(ticket, ".")
	payload, _ := base64.RawURLEncoding.DecodeString(token)
	var signed linkQuoteTicket
	if json.Unmarshal(payload, &signed) != nil || signed.Expires != observed.Add(linkQuoteLifetime).Unix() {
		t.Fatal("ticket should expire with earliest market observation")
	}
	global := browser.call(http.MethodPost, root+"invoice-price", input, testOrigin, http.StatusOK).Data["ticket"].(string)
	if _, err = svc.VerifyLinkQuote("", global); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.VerifyLinkQuote(project, global); !errors.Is(err, linkv2.ErrQuote) {
		t.Fatal("unscoped quote accepted for a project")
	}
	delete(input, "for_link")
	if legacy := browser.call(http.MethodPost, root+"invoice-price", input, testOrigin, http.StatusOK); legacy.Data["ticket"] != nil {
		t.Fatal("legacy quote returned a ticket")
	}
}
