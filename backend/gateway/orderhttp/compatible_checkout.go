package orderhttp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
	"github.com/smisla-net/huetix/backend/runtimecfg"
)

const compatibleAssets = "/pay/checkout-assets/"

//go:embed compatible/*.mjs compatible/*.css compatible/checkout.html
var compatibleCheckoutFiles embed.FS

var compatiblePage = template.Must(template.ParseFS(compatibleCheckoutFiles, "compatible/checkout.html"))

type compatibleAsset struct {
	wire []byte
	mime string
	path string
}

// Embed a small payment-only client for profiles without the sealed Workspace pair
// or with a public buyer wire that the configured Workspace client cannot consume.
var compatibleCheckout = func() map[string]compatibleAsset {
	assets := map[string]compatibleAsset{}
	for _, name := range []string{"qr.mjs", "chat.mjs", "checkout.mjs", "checkout.css"} {
		wire, err := fs.ReadFile(compatibleCheckoutFiles, "compatible/"+name)
		if err != nil {
			panic(err)
		}
		mime := "text/javascript; charset=utf-8"
		if name == "checkout.css" {
			mime = "text/css; charset=utf-8"
		}
		if name == "checkout.mjs" {
			for _, dep := range []string{"qr.mjs", "chat.mjs"} {
				wire = bytes.ReplaceAll(wire, []byte("./"+dep), []byte(compatibleAssets+assets[dep].path))
			}
		}
		assets[name] = compatibleAsset{wire: wire, mime: mime, path: fmt.Sprintf("%x/%s", sha256.Sum256(wire), name)}
	}
	return assets
}()

func (h *Handler) mountBuyerAssets(router gin.IRouter) {
	router.GET(buyerUIPrefix+"*file", h.serveBuyerUIAsset)
	router.HEAD(buyerUIPrefix+"*file", h.serveBuyerUIAsset)
	router.GET(compatibleAssets+"*file", h.serveCompatibleAsset)
	router.HEAD(compatibleAssets+"*file", h.serveCompatibleAsset)
}

func (h *Handler) serveCompatibleAsset(c *gin.Context) {
	privacy(c)
	c.Writer.Header().Add("Vary", "Origin")
	r := c.Request
	if h.admit(r, h.config.CheckoutOrigin, false) {
		for name, asset := range compatibleCheckout {
			if r.URL.Path == compatibleAssets+asset.path {
				c.Header("Cross-Origin-Resource-Policy", "same-origin")
				c.Header("Content-Type", asset.mime)
				http.ServeContent(c.Writer, r, name, time.Time{}, bytes.NewReader(asset.wire))
				return
			}
		}
	}
	c.Status(http.StatusNotFound)
}

// Check retired and demo invoices the same way before invoking either client.
func (h *Handler) demoBuyerRecipient(c *gin.Context, trade string) (name string, demo bool, err error) {
	if !h.config.DemoCheckout {
		return "", false, nil
	}
	store, ok := h.config.Store.(*orderstore.Store)
	if !ok || store.DB == nil {
		return "", false, errBuyerUI
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	err = store.DB.QueryRowContext(ctx, `
		SELECT d.recipient FROM huetix_coss.demo_orders d JOIN (
			SELECT project_id,external_order_id FROM huetix_m0.orders WHERE trade_id=$1
			UNION ALL SELECT project_id,external_order_id FROM huetix_utxo.invoices WHERE trade_id=$1
		) i ON (i.project_id,i.external_order_id)=(d.project_id,d.external_id)`, trade).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return name, err == nil, err
}

const demoCheckoutWarning = `<p role="alert">Demo checkout: do not send funds. / Демо-оплата: не отправляйте средства. / 演示付款：请勿转账。</p>`

func (h *Handler) checkoutPageFailure(c *gin.Context, status int) {
	if status == http.StatusServiceUnavailable {
		warning := ""
		if h.config.DemoCheckout {
			// When the lookup failed we cannot rule out a demo invoice.
			warning = demoCheckoutWarning
		}
		c.Data(status, "text/html; charset=utf-8", []byte(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Checkout temporarily unavailable</title></head>
<body><main>
<h1>Checkout temporarily unavailable</h1>
<p>If you already sent a transfer, do not send it again. This page could not check the payment status.</p>
<section lang="ru"><h2>Страница оплаты временно недоступна</h2>
<p>Если вы уже отправили перевод, не отправляйте его повторно. Сейчас не удалось проверить статус оплаты.</p></section>
<section lang="zh"><h2>付款页暂时无法使用</h2>
<p>如果您已经转账，请勿再次付款。暂时无法查询付款状态。</p></section>`+warning+`
<p><a href="">Retry checkout / Повторить / 重试</a></p>
</main></body></html>`))
		return
	}
	if h.config.DemoCheckout {
		c.Data(status, "text/html; charset=utf-8", []byte(`<!doctype html><html lang="en"><meta charset="utf-8">
<title>Invoice unavailable</title><main><h1>Invoice unavailable</h1>`+demoCheckoutWarning+`</main></html>`))
		return
	}
	c.String(status, "order not available")
}

func (h *Handler) checkout(c *gin.Context) {
	privacy(c)
	trade := c.Param("trade_id")
	if !h.admit(c.Request, h.config.CheckoutOrigin, false) || !validTradeID(trade) {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Content-Security-Policy", buyerUICSP)
	c.Header("X-Frame-Options", "DENY")
	snapshot, status := h.buyerSnapshot(c, trade, false)
	if status != http.StatusOK {
		h.checkoutPageFailure(c, status)
		return
	}
	saved, err := json.Marshal(snapshot)
	if err != nil {
		h.checkoutPageFailure(c, http.StatusServiceUnavailable)
		return
	}
	var terms struct {
		Method string `json:"trade_type"`
	}
	if err := json.Unmarshal(saved, &terms); err != nil {
		h.checkoutPageFailure(c, http.StatusServiceUnavailable)
		return
	}
	recipient, demo, err := h.demoBuyerRecipient(c, trade)
	if err != nil {
		h.checkoutPageFailure(c, http.StatusServiceUnavailable)
		return
	}
	if h.buyerUI != nil && h.useWorkspaceCheckout(terms.Method) {
		h.serveWorkspaceCheckout(c, demo, recipient)
		return
	}
	view := struct {
		Terms, Script, CSS, DemoRecipient, PublicSourceSHA string
		Demo                                               bool
	}{
		Terms: string(saved), Demo: demo, DemoRecipient: recipient,
		Script:          compatibleAssets + compatibleCheckout["checkout.mjs"].path,
		CSS:             compatibleAssets + compatibleCheckout["checkout.css"].path,
		PublicSourceSHA: runtimecfg.PublicSourceRevision(),
	}
	var out bytes.Buffer
	if err := compatiblePage.ExecuteTemplate(&out, "checkout.html", view); err != nil {
		h.checkoutPageFailure(c, http.StatusServiceUnavailable)
		return
	}
	c.Data(http.StatusOK, "text/html; charset=utf-8", out.Bytes())
}

func (h *Handler) useWorkspaceCheckout(method string) bool {
	switch method {
	case "usdt.bep20":
		return h.config.CheckoutReadyPermit == nil
	case orderstore.TONNativeMethod:
		return h.config.BuyerUIGRAM
	case utxo.Bitcoin:
		return h.config.Bitcoin.Automatic()
	case utxo.Litecoin:
		return h.config.Litecoin.Automatic()
	default:
		return webBuyerMethod(method)
	}
}
