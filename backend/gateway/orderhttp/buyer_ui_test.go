package orderhttp

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/runtimecfg"
)

func testBuyerUIBundle(t *testing.T) fstest.MapFS {
	t.Helper()
	const js = "checkout-abcdefgh.js"
	const css = "checkout-ABCDEFGH.css"
	html := []byte(`<!doctype html><link href="` + buyerUIPrefix + css + `"><script src="` + buyerUIPrefix + js +
		`"></script><body data-checkout-profile="gateway" data-checkout-trade-binding="exact-v2" data-checkout-ui="huetix-v1"><div id="root"></div></body>`)
	sum := func(data []byte) string {
		digest := sha256.Sum256(data)
		return hex.EncodeToString(digest[:])
	}
	script := []byte("export {};" + strings.Repeat("/* compiled checkout */", 512))
	stylesheet := bytes.Repeat([]byte(".checkout-page{display:block}"), 512)
	manifest, err := json.Marshal(buyerUIManifest{
		Schema: buyerUISchema, HTML: sum(html),
		Assets: []buyerUIManifestAsset{{Name: css, SHA: sum(stylesheet)}, {Name: js, SHA: sum(script)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return fstest.MapFS{
		buyerUIEntry:    {Data: html},
		"manifest.json": {Data: manifest},
		"assets/" + js:  {Data: script},
		"assets/" + css: {Data: stylesheet},
	}
}

func TestWebBuyerSharesSavedOrderWireAndDefaultsToCompatibleCheckout(t *testing.T) {
	const path = checkoutPrefix + tradeA
	order := orderstore.Order{
		TradeID: tradeA, Status: "waiting", ProjectID: projectA, ExternalOrderID: "fixture",
		AmountPolicy: "m0-usdt-cent-allocation-v1", ChainID: 56,
		TokenContract: "0x55d398326f99059ff775485246999027b3197955",
		Recipient:     "0x1111111111111111111111111111111111111111",
		PriceUSD:      "0.11", PayableUSDT: "0.11", PayableRaw: "110000000000000000",
		CreatedAt: time.Now().Add(-time.Second).UTC().Truncate(time.Second),
	}
	order.ExpiresAt = order.CreatedAt.Add(20 * time.Minute)
	f := &fixture{rows: map[string]orderstore.Order{projectA: order}}
	engine := func(src fs.FS) *gin.Engine {
		t.Helper()
		h, err := New(Config{CheckoutOrigin: checkoutOrigin, OwnerOrigin: ownerOrigin, Store: f,
			BuyerUIAssets: src, MerchantProject: f.merchantProject,
			AuthorizeMerchantCreate: func(context.Context, *sql.Tx, string, string) error { return nil },
			OwnerProject:            func(*http.Request, string) error { return nil },
			AuthorizeOwnerCreate:    func(context.Context, *sql.Tx, *http.Request, string) error { return nil },
			BuyerConfirming:         func(orderstore.Order) bool { return f.confirmed != nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		e := gin.New()
		h.MountBuyer(e)
		return e
	}
	bundle := testBuyerUIBundle(t)
	stock, workspace := engine(nil), engine(bundle)
	on := request(t, workspace, "GET", checkoutOrigin+path, "", map[string]string{"Accept-Encoding": "gzip"}, 200)
	off := request(t, stock, "GET", checkoutOrigin+path, "", nil, 200)
	if !bytes.Equal(on.Body.Bytes(), bundle[buyerUIEntry].Data) ||
		!bytes.Contains(off.Body.Bytes(), []byte(`data-checkout-ui="compatible-v1"`)) ||
		on.Header().Get("Content-Security-Policy") != buyerUICSP || on.Header().Get("Cache-Control") != "no-store" ||
		on.Header().Get("Content-Encoding") != "" {
		t.Fatal("buyer HTML selection or policy differs from the expected boundary")
	}
	if got := off.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("stock checkout Referrer-Policy = %q", got)
	}
	const repo = "https://github.com/smisla-net/huetix"
	html := off.Body.String()
	if pin := runtimecfg.PublicSourceRevision(); pin != "" {
		for _, url := range []string{repo + "/tree/" + pin, repo + "/blob/" + pin + "/LICENSE"} {
			if !strings.Contains(html, `href="`+url+`" target="_blank" rel="noopener noreferrer"`) {
				t.Errorf("stock checkout missing public source link %s", url)
			}
		}
	} else if strings.Contains(html, repo) || strings.Contains(html, "checkout-source-links") {
		t.Error("stock checkout advertised source without an explicit public build")
	}
	assetURL := checkoutOrigin + buyerUIPrefix + "checkout-abcdefgh.js"
	js := request(t, workspace, "GET", assetURL, "", nil, 200)
	request(t, stock, "GET", assetURL, "", map[string]string{"Accept-Encoding": "gzip"}, 404)
	legacyCSS := checkoutOrigin + compatibleAssets + compatibleCheckout["checkout.css"].path
	legacy := request(t, stock, "GET", legacyCSS, "", map[string]string{"Accept-Encoding": "gzip"}, 200)
	if legacy.Header().Get("Content-Encoding") != "" || legacy.Header().Get("Vary") != "Origin" {
		t.Fatalf("stock checkout asset: %v", legacy.Header())
	}
	request(t, workspace, "GET", ownerOrigin+path, "", nil, 404)
	request(t, workspace, "GET", checkoutOrigin+checkoutPrefix+tradeB, "", nil, 404)
	if js.Header().Get("Content-Type") != "text/javascript; charset=utf-8" ||
		js.Header().Get("Cache-Control") != "no-store" || !bytes.Equal(js.Body.Bytes(), bundle["assets/checkout-abcdefgh.js"].Data) {
		t.Fatal("Workspace JS asset response is not exact")
	}
	for _, phase := range []struct {
		status string
		found  bool
		marker string
	}{
		{"waiting", false, `"status":1`},
		{"waiting", true, `"confirmation_state":"confirming"`},
		{"expired", false, `"status":3`},
		{"paid", false, `"status":2`},
	} {
		order.Status = phase.status
		if phase.found {
			f.confirmed = func(orderstore.Order) bool { return true }
		} else {
			f.confirmed = nil
		}
		f.rows[projectA] = order
		body := `{"trade_id":"` + tradeA + `"}`
		headers := map[string]string{"Content-Type": "application/json", "Origin": checkoutOrigin, "Accept-Encoding": "gzip"}
		a := request(t, workspace, "POST", checkoutOrigin+infoPath, body, headers, 200)
		b := request(t, stock, "POST", checkoutOrigin+infoPath, body, headers, 200)
		if !bytes.Equal(a.Body.Bytes(), b.Body.Bytes()) || !strings.Contains(a.Body.String(), phase.marker) ||
			a.Header().Get("Content-Encoding") != "" || b.Header().Get("Content-Encoding") != "" {
			t.Fatal("Workspace must consume the exact existing buyer-state wire")
		}
	}
	if f.createCalls != 0 || webBuyerMethod("bitcoin.btc") || webBuyerMethod("litecoin.ltc") || webBuyerMethod("usdc.trc20") {
		t.Fatal("read-only checkout selected an unsupported rail or reached invoice issuance")
	}
}

func TestWebBuyerLeavesNativeGRAMOnStock(t *testing.T) {
	if webBuyerMethod("ton.gram") || !webBuyerMethod("usdt.ton") {
		t.Fatal("native GRAM must retain its accurately labeled stock shell without removing USDT on TON")
	}
}

func TestWebBuyerRejectsAnIncompleteOrMixedAssetBundle(t *testing.T) {
	bundle := testBuyerUIBundle(t)
	bundle["assets/checkout-abcdefgh.js"] = &fstest.MapFile{Data: []byte("export { }")}
	if _, err := loadBuyerUIBundle(bundle); err != errBuyerUI {
		t.Fatal("Workspace buyer accepted bytes different from its manifest")
	}
}

// Requirement comes from the admitted gateway's text-only support profile.
// A stale HTML or JS marker alone cannot suppress the working stock chat.
func TestBuyerUIWebChatSelectsOnlySealedPairedCapability(t *testing.T) {
	for _, tc := range []struct {
		name                                                                          string
		mode                                                                          BuyerUISupportMode
		html, js, lifecycleHTML, lifecycleJS, unsealed, duplicate, selected, rejected bool
	}{
		{name: "legacy without support requirement", selected: true},
		{name: "legacy with support requirement", mode: BuyerUISupportWebV1},
		{name: "only HTML", html: true, mode: BuyerUISupportWebV1},
		{name: "only JS", js: true, mode: BuyerUISupportWebV1},
		{name: "both sealed", html: true, js: true, mode: BuyerUISupportWebV1, selected: true},
		{name: "duplicate capability", html: true, js: true, duplicate: true, mode: BuyerUISupportWebV1},
		{name: "unsealed in support profile", html: true, js: true, unsealed: true, mode: BuyerUISupportWebV1},
		{name: "unknown support profile", html: true, js: true, mode: "unknown"},
		{name: "v2-only bundle on v3", html: true, js: true, mode: BuyerUISupportLifecycleV3},
		{name: "v3 HTML only", html: true, js: true, lifecycleHTML: true, mode: BuyerUISupportLifecycleV3},
		{name: "v3 JS only", html: true, js: true, lifecycleJS: true, mode: BuyerUISupportLifecycleV3},
		{name: "v3 markers without v2 text", lifecycleHTML: true, lifecycleJS: true, mode: BuyerUISupportLifecycleV3},
		{name: "both sealed dialects on v3", html: true, js: true, lifecycleHTML: true, lifecycleJS: true, mode: BuyerUISupportLifecycleV3, selected: true},
		{name: "both sealed dialects on v2", html: true, js: true, lifecycleHTML: true, lifecycleJS: true, mode: BuyerUISupportWebV1, selected: true},
		{name: "original invalid bundle refusal retained", html: true, unsealed: true, rejected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := testBuyerUIBundle(t)
			const script = "assets/checkout-abcdefgh.js"
			if tc.html {
				attrs := buyerUIWebChatAttr + `="web-v1"`
				if tc.duplicate {
					attrs += " " + buyerUIWebChatAttr + `="web-v1"`
				}
				src[buyerUIEntry].Data = bytes.Replace(src[buyerUIEntry].Data, []byte("<body "), []byte("<body "+attrs+" "), 1)
			}
			if tc.js {
				src[script].Data = []byte("export const capability='" + buyerUIWebChatJS + "'")
			}
			if tc.lifecycleHTML {
				src[buyerUIEntry].Data = bytes.Replace(src[buyerUIEntry].Data, []byte("<body "), []byte("<body "+buyerUILifecycleAttr+`="v3" `), 1)
			}
			if tc.lifecycleJS {
				src[script].Data = append(src[script].Data, []byte(";export const lifecycle='"+buyerUILifecycleJS+"'")...)
			}
			if !tc.unsealed {
				sum := func(data []byte) string {
					digest := sha256.Sum256(data)
					return hex.EncodeToString(digest[:])
				}
				var manifest buyerUIManifest
				if err := json.Unmarshal(src["manifest.json"].Data, &manifest); err != nil {
					t.Fatal(err)
				}
				manifest.HTML = sum(src[buyerUIEntry].Data)
				for i, asset := range manifest.Assets {
					manifest.Assets[i].SHA = sum(src["assets/"+asset.Name].Data)
				}
				var err error
				src["manifest.json"].Data, err = json.Marshal(manifest)
				if err != nil {
					t.Fatal(err)
				}
			}
			got, err := selectBuyerUIBundle(src, tc.mode)
			if (err != nil) != tc.rejected || (got != nil) != tc.selected {
				t.Fatal("unexpected safe presentation selection", got != nil, err)
			}
		})
	}
}

// Quoted, comment, duplicate or wrong-mode markers are not actual bootstrap
// attributes. The gate must not replace the stock checkout for these inputs.
func TestBuyerUIBodyCapabilityRejectsQuotedAndWrongScope(t *testing.T) {
	const base = ` data-checkout-profile="gateway" data-checkout-trade-binding="exact-v2" data-checkout-ui="huetix-v1"`
	cases := []struct {
		name, wire string
		on         bool
	}{
		{"real", "<body" + base + ` data-checkout-support-client="web-v1" data-checkout-support-lifecycle-client="v3"><div id="root"></div></body>`, true},
		{"quoted", "<body" + base + ` title=' data-checkout-support-client="web-v1" '></body>`, false},
		{"comment", "<body" + base + `><!-- data-checkout-support-client="web-v1" --></body>`, false},
		{"wrong_mode", "<body" + base + ` data-checkout-support-client="web-v1" data-checkout-support-lifecycle-client="v2"></body>`, false},
		{"duplicate", "<body" + base + ` data-checkout-support-client="web-v1" data-checkout-support-client="web-v1"></body>`, false},
		{"mixed_case_conflict", "<body" + base + ` DATA-CHECKOUT-SUPPORT-CLIENT=web-v1 data-checkout-support-client="off" class="dark"></body>`, false},
		{"repeated_lifecycle", "<body" + base + ` data-checkout-support-client="web-v1" data-checkout-support-lifecycle-client="v3" DATA-CHECKOUT-SUPPORT-LIFECYCLE-CLIENT="v3"></body>`, false},
		{"repeated_profile", "<body" + base + ` data-checkout-profile="gateway" data-checkout-support-client="web-v1"></body>`, false},
		{"distinct_attributes", "<BODY\n hidden" + base + ` title='x > y data-checkout-support-client="other"' DATA-CHECKOUT-SUPPORT-CLIENT = 'web-v1' class=dark ></BODY>`, true},
		{"different_body", "<body" + base + `></body><body data-checkout-support-client="web-v1"></body>`, false},
		{"wrong_bootstrap", `<body title='data-checkout-profile="gateway"' data-checkout-trade-binding="exact-v2" data-checkout-ui="huetix-v1" data-checkout-support-client="web-v1"></body>`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := buyerUIBodyCapabilities([]byte(tc.wire))[buyerUIWebChatAttr] == "web-v1"; got != tc.on {
				t.Fatal("unexpected parsed capability", got)
			}
		})
	}
}

func TestCompatibleCheckoutDemoHelpUsesOnlyTheGuestPage(t *testing.T) {
	for _, demo := range []bool{false, true} {
		var page bytes.Buffer
		view := gin.H{"Demo": demo, "Terms": "{}", "Script": "/script", "CSS": "/style", "DemoRecipient": "Fixture store"}
		if err := compatiblePage.ExecuteTemplate(&page, "checkout.html", view); err != nil {
			t.Fatal(err)
		}
		html := page.String()
		if strings.Contains(html, `data-demo-checkout-help`) != demo ||
			strings.Contains(html, `id="checkoutChatForm"`) == demo ||
			strings.Contains(html, `<textarea`) == demo {
			t.Fatalf("unexpected support markup for demo=%v", demo)
		}
	}
}

func TestDemoCheckoutFailurePreventsSending(t *testing.T) {
	h := &Handler{config: Config{DemoCheckout: true}}
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusNotFound} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		h.checkoutPageFailure(c, status)
		if rec.Code != status || !strings.Contains(rec.Body.String(), "Demo checkout: do not send funds") ||
			strings.Contains(rec.Body.String(), "checkout-assets") {
			t.Fatalf("demo error %d left payment ambiguous", status)
		}
	}
}

func TestBuyerStaticGzipOnRegisteredRoutes(t *testing.T) {
	bundle := testBuyerUIBundle(t)
	for _, profile := range []struct {
		name string
		demo bool
	}{{"ordinary", false}, {"demo", true}} {
		t.Run(profile.name, func(t *testing.T) {
			f := &fixture{}
			h, err := New(Config{
				CheckoutOrigin: checkoutOrigin, OwnerOrigin: ownerOrigin, DemoCheckout: profile.demo,
				Store: f, BuyerUIAssets: bundle, MerchantProject: f.merchantProject,
				AuthorizeMerchantCreate: func(context.Context, *sql.Tx, string, string) error { return nil },
				OwnerProject:            func(*http.Request, string) error { return nil },
				AuthorizeOwnerCreate:    func(context.Context, *sql.Tx, *http.Request, string) error { return nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			e := gin.New()
			h.MountBuyer(e)
			for _, file := range []struct{ name, mime string }{
				{"checkout-abcdefgh.js", "text/javascript; charset=utf-8"},
				{"checkout-ABCDEFGH.css", "text/css; charset=utf-8"},
			} {
				t.Run(file.name, func(t *testing.T) {
					target := checkoutOrigin + buyerUIPrefix + file.name
					want := bundle["assets/"+file.name].Data
					headers := map[string]string{"Accept-Encoding": "gzip", "Origin": checkoutOrigin}
					r := request(t, e, http.MethodGet, target, "", headers, 200)
					vary := r.Header().Values("Vary")
					size := r.Body.Len()
					if r.Header().Get("Content-Encoding") != "gzip" || size*5 >= len(want)*2 ||
						r.Header().Get("Content-Length") != strconv.Itoa(size) ||
						r.Header().Get("Content-Type") != file.mime ||
						r.Header().Get("Cache-Control") != "no-store" ||
						r.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" ||
						r.Header().Get("X-Content-Type-Options") != "nosniff" ||
						!slices.Contains(vary, "Origin") || !slices.Contains(vary, "Accept-Encoding") {
						t.Fatalf("gzip asset headers: %v", r.Header())
					}
					z, err := gzip.NewReader(r.Body)
					if err != nil {
						t.Fatal(err)
					}
					data, err := io.ReadAll(z)
					z.Close()
					if err != nil || !bytes.Equal(data, want) {
						t.Fatalf("gzip decoded to different content: %v", err)
					}
					head := request(t, e, http.MethodHead, target, "", headers, 200)
					if head.Body.Len() != 0 || head.Header().Get("Content-Encoding") != "gzip" ||
						head.Header().Get("Content-Length") != strconv.Itoa(size) {
						t.Fatalf("HEAD: %v", head.Header())
					}
					plain := request(t, e, http.MethodGet, target, "", map[string]string{"Accept-Encoding": "gzip;q=0"}, 200)
					if plain.Header().Get("Content-Encoding") != "" || !bytes.Equal(plain.Body.Bytes(), want) ||
						!slices.Contains(plain.Header().Values("Vary"), "Accept-Encoding") {
						t.Fatalf("identity: %v", plain.Header())
					}
					headers["Range"] = "bytes=1-8"
					partial := request(t, e, http.MethodGet, target, "", headers, 206)
					if partial.Header().Get("Content-Encoding") != "" || !bytes.Equal(partial.Body.Bytes(), want[1:9]) {
						t.Fatalf("Range: %v", partial.Header())
					}
					delete(headers, "Range")
					headers["Origin"] = ownerOrigin
					denied := request(t, e, http.MethodGet, target, "", headers, 404)
					if denied.Body.Len() != 0 || denied.Header().Get("Content-Encoding") != "" ||
						denied.Header().Get("Vary") != "Origin" {
						t.Fatalf("foreign origin: %v", denied.Header())
					}
				})
			}
		})
	}
}
