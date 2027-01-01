package orderhttp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	htmltext "html"
	"io"
	"io/fs"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/internal/staticgzip"
	"golang.org/x/net/html"
)

const (
	buyerUIPrefix        = "/checkout/official/assets/ui/assets/"
	buyerUIEntry         = "buyer-checkout.html"
	buyerUISchema        = "huetix-buyer-v1"
	buyerUIWebChatAttr   = "data-checkout-support-client"
	buyerUIWebChatJS     = "huetix-buyer-web-chat-v1"
	buyerUILifecycleAttr = "data-checkout-support-lifecycle-client"
	buyerUILifecycleJS   = "huetix-buyer-web-chat-lifecycle-v3"
	buyerUICSP           = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; font-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
)

var (
	buyerUIName = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_-]{0,95}-[A-Za-z0-9_-]{8}\\.(css|js|svg|woff2)$")
	buyerUISHA  = regexp.MustCompile("^[a-f0-9]{64}$")
	errBuyerUI  = errors.New("compiled checkout assets are incomplete or do not match their manifest")
)

type buyerUIManifest struct {
	Schema string                 `json:"schema"`
	HTML   string                 `json:"html_sha256"`
	Assets []buyerUIManifestAsset `json:"assets"`
}

type buyerUIManifestAsset struct {
	Name string `json:"name"`
	SHA  string `json:"sha256"`
}

type buyerUIAsset struct {
	wire, gzip []byte
	mime       string
}

type buyerUIBundle struct {
	page           []byte
	files          map[string]buyerUIAsset
	webChatV1      bool
	webLifecycleV3 bool
}

// webBuyerMethod matches exact stored methods for the buyer interface.
// useWorkspaceCheckout handles native GRAM and UTXO methods separately.
// Selection does not use client queries, readiness or method aliases.
func webBuyerMethod(method string) bool {
	switch method {
	case "usdt.bep20", "usdc.bep20", "bsc.bnb", "usdt.ton",
		"usdt.trc20", "tron.trx", "ethereum.eth", "usdt.erc20", "usdc.erc20":
		return true
	default:
		return false
	}
}

func buyerUIBytes(src fs.FS, file string, max int64) ([]byte, error) {
	f, err := src.Open(file)
	if err != nil {
		return nil, errBuyerUI
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() || stat.Size() < 1 || stat.Size() > max {
		return nil, errBuyerUI
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || int64(len(data)) != stat.Size() {
		return nil, errBuyerUI
	}
	return data, nil
}

func buyerUIDigest(wire []byte, declared string) bool {
	sum := sha256.Sum256(wire)
	return buyerUISHA.MatchString(declared) && declared == hex.EncodeToString(sum[:])
}

func loadBuyerUIBundle(src fs.FS) (*buyerUIBundle, error) {
	top, err := fs.ReadDir(src, ".")
	if err != nil || len(top) != 3 || top[0].Name() != "assets" || !top[0].IsDir() ||
		top[1].Name() != buyerUIEntry || top[2].Name() != "manifest.json" {
		return nil, errBuyerUI
	}
	wire, err := buyerUIBytes(src, "manifest.json", 16<<10)
	if err != nil {
		return nil, errBuyerUI
	}
	var manifest buyerUIManifest
	decoder := json.NewDecoder(bytes.NewReader(wire))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&manifest) != nil || decoder.Decode(new(any)) != io.EOF ||
		manifest.Schema != buyerUISchema || len(manifest.Assets) < 2 || len(manifest.Assets) > 32 {
		return nil, errBuyerUI
	}
	html, err := buyerUIBytes(src, buyerUIEntry, 8<<10)
	if err != nil || !buyerUIDigest(html, manifest.HTML) {
		return nil, errBuyerUI
	}
	for _, marker := range []string{
		`data-checkout-profile="gateway"`,
		`data-checkout-trade-binding="exact-v2"`,
		`data-checkout-ui="huetix-v1"`,
		`<div id="root"></div>`,
	} {
		if !bytes.Contains(html, []byte(marker)) {
			return nil, errBuyerUI
		}
	}
	files, err := fs.ReadDir(src, "assets")
	if err != nil || len(files) != len(manifest.Assets) {
		return nil, errBuyerUI
	}
	assets := make(map[string]buyerUIAsset, len(files))
	var css, js, chatMarkers, lifecycleMarkers int
	for _, item := range manifest.Assets {
		if !buyerUIName.MatchString(item.Name) {
			return nil, errBuyerUI
		}
		if _, exists := assets[item.Name]; exists {
			return nil, errBuyerUI
		}
		data, err := buyerUIBytes(src, "assets/"+item.Name, 1<<20)
		if err != nil || !buyerUIDigest(data, item.SHA) {
			return nil, errBuyerUI
		}
		mime := ""
		switch {
		case strings.HasSuffix(item.Name, ".js"):
			js++
			chatMarkers += bytes.Count(data, []byte(buyerUIWebChatJS))
			lifecycleMarkers += bytes.Count(data, []byte(buyerUILifecycleJS))
			if !bytes.Contains(html, []byte(`src="`+buyerUIPrefix+item.Name+`"`)) {
				return nil, errBuyerUI
			}
			mime = "text/javascript; charset=utf-8"
		case strings.HasSuffix(item.Name, ".css"):
			css++
			if !bytes.Contains(html, []byte(`href="`+buyerUIPrefix+item.Name+`"`)) {
				return nil, errBuyerUI
			}
			mime = "text/css; charset=utf-8"
		case strings.HasSuffix(item.Name, ".svg"):
			mime = "image/svg+xml"
		case strings.HasSuffix(item.Name, ".woff2"):
			mime = "font/woff2"
		}
		asset := buyerUIAsset{wire: data, mime: mime}
		if strings.HasSuffix(item.Name, ".js") || strings.HasSuffix(item.Name, ".css") {
			asset.gzip = staticgzip.Encode(data)
		}
		assets[item.Name] = asset
	}
	if css != 1 || js != 1 {
		return nil, errBuyerUI
	}
	// This is a sealed, compile-time presentation capability, not client
	// input or server support admission. Both markers must be unique.
	body := buyerUIBodyCapabilities(html)
	chat := chatMarkers == 1 && body[buyerUIWebChatAttr] == "web-v1"
	lifecycle := chat && lifecycleMarkers == 1 && body[buyerUILifecycleAttr] == "v3"
	return &buyerUIBundle{page: html, files: assets, webChatV1: chat, webLifecycleV3: lifecycle}, nil
}

// The sealed checkout uses ordinary ASCII attribute names. Consume one
// declaration at a time, keeping quoted values (including spaces) intact.
var buyerUIBodyAttr = regexp.MustCompile(`^\s+([A-Za-z_:][A-Za-z0-9_.:-]*)(?:\s*=\s*(?:"[^"]*"|'[^']*'|[^\s"'=<>\x60]+))?`)

// Validate a single bootstrap body against both its source and the DOM.
// The HTML tokenizer can discard duplicate names before TagAttr returns.
func buyerUIBodyCapabilities(wire []byte) map[string]string {
	z := html.NewTokenizer(bytes.NewReader(wire))
	var attrs map[string]string
scan:
	for {
		kind := z.Next()
		switch kind {
		case html.ErrorToken:
			if z.Err() != io.EOF {
				return nil
			}
			break scan
		case html.SelfClosingTagToken, html.StartTagToken:
			raw := string(z.Raw())
			if tag, _ := z.TagName(); string(tag) != "body" {
				continue
			}
			if attrs != nil || kind != html.StartTagToken || len(raw) < len("<body>") || !strings.HasSuffix(raw, ">") {
				return nil
			}
			rest := raw[len("<body") : len(raw)-1]
			attrs = make(map[string]string)
			for key, value, more := z.TagAttr(); len(key) != 0; key, value, more = z.TagAttr() {
				k := string(key)
				match := buyerUIBodyAttr.FindStringSubmatch(rest)
				if match == nil || !strings.EqualFold(match[1], k) {
					return nil
				}
				rest = rest[len(match[0]):]
				if _, duplicate := attrs[k]; duplicate {
					return nil
				}
				attrs[k] = string(value)
				if !more {
					break
				}
			}
			if strings.Trim(rest, " \t\r\n\f") != "" {
				return nil
			}
		}
	}
	if attrs["data-checkout-profile"] != "gateway" ||
		attrs["data-checkout-trade-binding"] != "exact-v2" ||
		attrs["data-checkout-ui"] != "huetix-v1" {
		return nil
	}
	if v, present := attrs[buyerUIWebChatAttr]; present && v != "web-v1" {
		return nil
	}
	if v, present := attrs[buyerUILifecycleAttr]; present && v != "v3" {
		return nil
	}
	doc, err := html.Parse(bytes.NewReader(wire))
	if err != nil {
		return nil
	}
	for n := doc.FirstChild; n != nil; n = n.NextSibling {
		if n.Type != html.ElementNode || n.Data != "html" {
			continue
		}
		for body := n.FirstChild; body != nil; body = body.NextSibling {
			if body.Type != html.ElementNode || body.Data != "body" || body.Namespace != "" {
				continue
			}
			if len(body.Attr) != len(attrs) {
				return nil
			}
			for _, attr := range body.Attr {
				if v, present := attrs[attr.Key]; attr.Namespace != "" || !present || v != attr.Val {
					return nil
				}
			}
			return attrs
		}
	}
	return nil
}

// BuyerUISupportMode describes a profile already admitted by the gateway.
// Empty means no supported checkout WebChat was configured.
type BuyerUISupportMode string

const (
	BuyerUISupportWebV1       BuyerUISupportMode = "web-v1"
	BuyerUISupportLifecycleV3 BuyerUISupportMode = "lifecycle-v3"
)

func selectBuyerUIBundle(src fs.FS, mode BuyerUISupportMode) (*buyerUIBundle, error) {
	if src == nil {
		return nil, nil
	}
	bundle, err := loadBuyerUIBundle(src)
	if mode == "" {
		return bundle, err
	}
	if err == nil && bundle != nil &&
		(mode == BuyerUISupportWebV1 && bundle.webChatV1 ||
			mode == BuyerUISupportLifecycleV3 && bundle.webLifecycleV3) {
		return bundle, nil
	}
	// Unknown profile, missing capability or corrupt UI cannot displace
	// the working stock checkout. Support router is unchanged.
	return nil, nil
}

func (h *Handler) serveBuyerUIPage(c *gin.Context) {
	h.serveWorkspaceCheckout(c, false, "")
}

func (h *Handler) serveWorkspaceCheckout(c *gin.Context, demo bool, recipient string) {
	c.Header("Content-Security-Policy", buyerUICSP)
	c.Header("X-Frame-Options", "DENY")
	page := h.buyerUI.page
	if demo {
		if !bytes.Contains(page, []byte("</head>")) {
			h.checkoutPageFailure(c, http.StatusServiceUnavailable)
			return
		}
		page = bytes.Replace(page, []byte("</head>"), []byte(`<meta name="huetix-demo" content="payment"><meta name="huetix-demo-recipient" content="`+htmltext.EscapeString(recipient)+`"></head>`), 1)
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", page)
}

func (h *Handler) serveBuyerUIAsset(c *gin.Context) {
	privacy(c)
	c.Writer.Header().Add("Vary", "Origin")
	r := c.Request
	if h.buyerUI == nil || !h.admit(r, h.config.CheckoutOrigin, false) || !strings.HasPrefix(r.URL.Path, buyerUIPrefix) {
		c.Status(http.StatusNotFound)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, buyerUIPrefix)
	asset, ok := h.buyerUI.files[name]
	if !ok {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Cross-Origin-Resource-Policy", "same-origin")
	c.Header("Content-Type", asset.mime)
	staticgzip.Serve(c.Writer, r, name, asset.wire, asset.gzip)
}
