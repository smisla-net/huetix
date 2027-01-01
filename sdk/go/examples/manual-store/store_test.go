package store

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	merchant "github.com/smisla-net/huetix/sdk/go"
)

func TestExactPrices(t *testing.T) {
	for _, f := range merchant.ManualFiatCurrencyFormats() {
		price := "12345678901234567890123456789"
		if f.Scale != 0 {
			price += "." + strings.Repeat("9", f.Scale)
		}
		if !(Intent{"order_1", f.Currency, price}).valid() {
			t.Fatal(f.Currency)
		}
		for _, bad := range []string{"", "0", "0.00", "0.000", "00", "-1", "+1", "0" + price, "9" + price, price + ".", "1e4", "1.0", "1.9999", "1,00", "1\n"} {
			if (Intent{"order_1", f.Currency, bad}).valid() {
				t.Fatal(f.Currency, bad)
			}
		}
	}
	for _, bad := range []Intent{{"", "JPY", "1"}, {"x", "BTC", "1"}, {"x", "JPY", "1.00"}, {"x", "KWD", "1.00"}, {"x", "EUR", "1"}, {"x", "USD", "1.234"}} {
		if bad.valid() {
			t.Fatal(bad)
		}
	}
}

func fixture() Config {
	r := Rule{ProjectID: "prj_" + strings.Repeat("a", 32), Origin: "https://pay.example.org", Fiat: "JPY",
		CallbackURL: "https://receiver.example.org/notify", KeyVersion: "3", From: 1000, To: 2000}
	return Config{ProjectID: r.ProjectID, Origin: r.Origin, CallbackURL: r.CallbackURL, CurrentVersion: "4",
		Rules: []Rule{r}, SigningKeys: map[string][]byte{"3": []byte("test-signing-material"), "4": []byte("next")}}
}

func TestHistoricalVersion(t *testing.T) {
	c := fixture()
	next := c.Rules[0]
	next.KeyVersion = "4"
	next.From = 2000
	next.To = 3000
	c.Rules = append(c.Rules, next)
	for ms, want := range map[int64]string{999: "", 1000: "3", 1999: "3", 2000: "4", 2999: "4", 3000: ""} {
		got, err := c.version("JPY", time.UnixMilli(ms))
		if got != want || (err == nil) != (want != "") {
			t.Fatal(ms, got)
		}
	}
	for _, change := range []func(*Config){
		func(c *Config) { c.Rules[0].From++ }, func(c *Config) { c.Rules[0].To-- },
		func(c *Config) { c.Rules[1].From-- }, func(c *Config) { c.Rules[0].Fiat = "USD" },
		func(c *Config) { c.Rules[0].Origin += "x" }, func(c *Config) { c.Rules[0].ProjectID += "x" },
		func(c *Config) { c.Rules[0].CallbackURL += "x" }, func(c *Config) { delete(c.SigningKeys, "3") },
	} {
		test := fixture()
		test.Rules = append(test.Rules, next)
		change(&test)
		if _, err := test.version("JPY", time.UnixMilli(1500)); err == nil {
			t.Fatal("accepted ambiguous or unconfirmed issuance")
		}
	}
}

func TestConfigurationAndRoute(t *testing.T) {
	c := fixture()
	s, err := New(new(sql.DB), c)
	if err != nil {
		t.Fatal(err)
	}
	c.SigningKeys["3"][0] = 'X'
	c.Rules[0].From++
	if string(s.cfg.SigningKeys["3"]) != "test-signing-material" || s.cfg.Rules[0].From != 1000 {
		t.Fatal("aliased inputs")
	}
	if strings.Contains(fmt.Sprintf("%#v %v", s, s.cfg), "test-signing-material") {
		t.Fatal("unredacted key")
	}
	for _, u := range []string{"http://receiver.example.org/notify", "https://other.example.org/notify", c.CallbackURL + "?", c.CallbackURL + "?x=1", c.CallbackURL + "/", "https://receiver.example.org/%6eotify"} {
		r := httptest.NewRequest(http.MethodPost, u, strings.NewReader("{}"))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != 400 {
			t.Fatal(u, w.Code)
		}
	}
	r := httptest.NewRequest(http.MethodPost, c.CallbackURL, strings.NewReader(strings.Repeat("x", 16385)))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatal(w.Code)
	}
}
