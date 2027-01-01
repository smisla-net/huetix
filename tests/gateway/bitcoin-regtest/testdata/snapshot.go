//go:build ignore

// Compile by file name with exactly one reader. No listener, database,
// wallet, owner login, payable issuer or network client is used here.
package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderhttp"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

const origin = "https://pay.example.org"
const control = "HXCONTROL000000001"

var ids = [2]string{"HUIREGTEST10000001", "HUIREGTEST10000002"}

// There is exactly one ordinary invoice. Other lookups must return missing
// so a missing regtest dispatch can never manufacture a buyer response.
type controlStore struct {
	orderhttp.Store
	now time.Time
}

func (s controlStore) GetByTradeID(_ context.Context, id string) (orderstore.Order, error) {
	if id != control {
		return orderstore.Order{}, orderstore.ErrMissing
	}
	return orderstore.Order{TradeID: id, PriceUSD: "12.30", PayableUSDT: "12.31", PayableRaw: "12310000000000000000",
		Recipient: "0x" + strings.Repeat("1", 40), AmountPolicy: "m0-usdt-cent-allocation-v1",
		Status: "waiting", CreatedAt: s.now, ExpiresAt: s.now.Add(20 * time.Minute)}, nil
}

type snapshot struct {
	Profile      string
	Time         int64
	OrdinaryPage string
	OrdinaryInfo json.RawMessage
	Assets       map[string]string
	Pages        map[string]string
	Info         map[string]map[string]json.RawMessage
}

func reply(router http.Handler, id string, html bool, want int) []byte {
	method, path, body := "POST", "/api/v1/pay/info", `{"trade_id":"`+id+`"}`
	if html {
		method, path, body = "GET", "/pay/checkout/"+id, ""
	}
	r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
	if !html {
		r.Header.Set("Content-Type", "application/json")
	}
	out := httptest.NewRecorder()
	router.ServeHTTP(out, r)
	if out.Code != want || out.Header().Get("Cache-Control") != "no-store" ||
		out.Header().Get("Referrer-Policy") != "no-referrer" || out.Body.Len() > 128<<10 {
		panic("unexpected buyer response")
	}
	return out.Body.Bytes()
}

func main() {
	gin.SetMode(gin.ReleaseMode)
	now := time.Now().UTC().Truncate(time.Second)
	denied := errors.New("fixture cannot authorize orders")
	auth := func(context.Context, string) (string, error) { return "", denied }
	cfg := orderhttp.Config{
		Store: controlStore{now: now}, CheckoutOrigin: origin, OwnerOrigin: "https://owner.example.org",
		MerchantProject: auth, MerchantReadProject: auth,
		OwnerProject:            func(*http.Request, string) error { return denied },
		AuthorizeOwnerCreate:    func(context.Context, *sql.Tx, *http.Request, string) error { return denied },
		AuthorizeMerchantCreate: func(context.Context, *sql.Tx, string, string) error { return denied },
	}
	state := "waiting"
	profile := selectReader(&cfg, now, &state)
	h, err := orderhttp.New(cfg)
	if err != nil {
		panic("fixture setup")
	}
	router := gin.New()
	h.MountBuyer(router)
	out := snapshot{Profile: profile, Time: now.Unix(), OrdinaryPage: string(reply(router, control, true, 200)), OrdinaryInfo: reply(router, control, false, 200),
		Pages: map[string]string{}, Info: map[string]map[string]json.RawMessage{}}
	if strings.Contains(out.OrdinaryPage, `data-checkout-ui="compatible-v1"`) {
		out.Assets = map[string]string{}
		path := regexp.MustCompile(`/pay/checkout-assets/[0-9a-f]{64}/[a-z]+\.(?:mjs|css)`)
		var collect func(string)
		collect = func(page string) {
			for _, url := range path.FindAllString(page, -1) {
				if _, ok := out.Assets[url]; ok {
					continue
				}
				req := httptest.NewRequest(http.MethodGet, origin+url, nil)
				result := httptest.NewRecorder()
				router.ServeHTTP(result, req)
				if result.Code != 200 || result.Header().Get("Cache-Control") != "no-store" {
					panic("asset unavailable")
				}
				out.Assets[url] = result.Body.String()
				collect(result.Body.String())
			}
		}
		collect(out.OrdinaryPage)
	}
	if strings.Contains(out.OrdinaryPage, "data-bitcoin-regtest-checkout") {
		panic("unexpected scope")
	}
	for _, id := range ids {
		if profile == "off" {
			for _, html := range []bool{true, false} {
				wire := reply(router, id, html, 404)
				if bytes.Contains(wire, []byte("bcrt1")) || bytes.Contains(wire, []byte("data-bitcoin-regtest-checkout")) {
					panic("unexpected coordinates")
				}
			}
			continue
		}
		state = "waiting"
		page := string(reply(router, id, true, 200))
		if !strings.Contains(page, `data-bitcoin-regtest-checkout="v1"`) || strings.Contains(page, "bcrt1") {
			panic("invoice scope")
		}
		out.Pages[id] = page
		out.Info[id] = map[string]json.RawMessage{}
		for _, state = range []string{"waiting", "expired", "paid"} {
			raw := reply(router, id, false, 200)
			if bytes.Contains(raw, []byte("prj_")) || bytes.Contains(raw, []byte("external_order_id")) || bytes.Contains(raw, []byte("txid")) {
				panic("unexpected buyer details")
			}
			out.Info[id][state] = raw
		}
		state = "inconsistent"
		for _, html := range []bool{true, false} {
			bad := reply(router, id, html, 503)
			if bytes.Contains(bad, []byte("bcrt1")) || bytes.Contains(bad, []byte("data-bitcoin-regtest-checkout")) {
				panic("inconsistent invoice accepted")
			}
		}
	}
	if json.NewEncoder(os.Stdout).Encode(out) != nil {
		panic("fixture output")
	}
}
