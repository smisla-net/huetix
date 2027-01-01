package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderhttp"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/tron"
)

// Unexpected storage methods fail rather than silently supplying additional
// data. The ordinary checkout's legacy lookup may only miss this TRON order.
type tronPreviewMissingLegacyOrders struct{ orderhttp.Store }

func (tronPreviewMissingLegacyOrders) GetByTradeID(context.Context, string) (orderstore.Order, error) {
	return orderstore.Order{}, orderstore.ErrMissing
}

func TestTRONCheckoutWithholdsRevokedPreviewHint(t *testing.T) {
	const checkout = "https://pay.example.org"
	created := time.Now().UTC().Truncate(time.Millisecond).Add(-time.Minute)
	a, err := tron.ParseAddress("41" + strings.Repeat("a", 40))
	if err != nil {
		t.Fatal("invalid fixture recipient")
	}
	invoice := orderhttp.TRONInvoice{
		ProjectID: "prj_" + strings.Repeat("a", 32), ExternalOrderID: "preview-revoked",
		TradeID: strings.Repeat("a", 18), Method: tron.USDT, Network: tron.Network,
		TokenContract: tron.USDTContract, Recipient: a.Base58, RecipientHex: a.Hex,
		PriceUSD: "1.00", Rate: "1", Base: "1.00", Adjustment: "0.00", Amount: "1.00", Raw: "1000000",
		Policy: "tron-asset-cent-allocation-v1", QuoteSource: "synthetic-preview", Status: "waiting",
		PaymentURL: checkout + "/pay/checkout/" + strings.Repeat("a", 18),
		CreatedAt:  created, ExpiresAt: created.Add(20 * time.Minute), QuoteAt: created,
	}
	peer := invoice
	peer.Method, peer.TokenContract, peer.TradeID = tron.TRX, "", strings.Repeat("b", 18)
	key := func(o orderhttp.TRONInvoice) tronPreviewKey {
		return tronPreviewKey{tronPreviewGroup{o.Method, o.RecipientHex}, o.ProjectID, o.TradeID,
			o.Raw, o.CreatedAt.UnixMilli(), o.ExpiresAt.UnixMilli()}
	}
	lease := time.Now().Add(18 * time.Second)
	p := &tronBuyerPreview{valid: map[tronPreviewKey]time.Time{key(invoice): lease, key(peer): lease}}

	// Real stock route, but a persistence-boundary stub carries the frozen
	// invoice. This running checkout no longer has a trustworthy scanner.
	// No database connection, RPC or actual network is needed to prove this.
	t.Run("stock checkout distinguishes a revoked live hint from a cold invoice", func(t *testing.T) {
		rt := &tronRuntime{preview: p}
		d := rt.dispatch(checkout)
		d.GetByTrade = func(_ context.Context, trade string) (orderhttp.TRONInvoice, error) {
			if trade != invoice.TradeID {
				return orderhttp.TRONInvoice{}, orderstore.ErrMissing
			}
			return invoice, nil
		}
		closed := errors.New("non-buyer authorization is not part of the fixture")
		h, e := orderhttp.New(orderhttp.Config{
			CheckoutOrigin: checkout, OwnerOrigin: "https://owner.example.org", Store: tronPreviewMissingLegacyOrders{}, TRON: d,
			MerchantProject:         func(context.Context, string) (string, error) { return "", closed },
			AuthorizeMerchantCreate: func(context.Context, *sql.Tx, string, string) error { return closed },
			OwnerProject:            func(*http.Request, string) error { return closed },
			AuthorizeOwnerCreate:    func(context.Context, *sql.Tx, *http.Request, string) error { return closed },
		})
		if e != nil {
			t.Fatal(e)
		}
		router := gin.New()
		h.MountBuyer(router)
		poll := func(want string) {
			t.Helper()
			req := httptest.NewRequest(http.MethodPost, checkout+"/api/v1/pay/info", strings.NewReader(`{"trade_id":"`+invoice.TradeID+`"}`))
			req.Header.Set("Origin", checkout)
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			var body struct {
				Code int                        `json:"status_code"`
				Data map[string]json.RawMessage `json:"data"`
			}
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Code != http.StatusOK ||
				string(body.Data["status"]) != "1" || string(body.Data["trade_id"]) != `"`+invoice.TradeID+`"` {
				t.Fatal("checkout did not keep the same saved Waiting invoice")
			}
			if string(body.Data["confirmation_state"]) != want {
				t.Fatal("revoked active hint and cold invoice did not have distinct advisories")
			}
		}
		poll(`"unverified"`)
		p.valid[key(invoice)] = lease.Add(-time.Minute)
		poll("")
		p.valid[key(invoice)] = lease
	})

	t.Run("one bounded read only for an exact live hint", func(t *testing.T) {
		var calls int
		revoke := false
		fault := false
		expire := false
		ready := func(ctx context.Context, method, recipient string, now time.Time) (bool, error) {
			calls++
			deadline, ok := ctx.Deadline()
			if !ok || deadline.Sub(now) > 250*time.Millisecond || recipient != a.Hex || method != tron.USDT && method != tron.TRX {
				t.Fatal("advisory did not use one bounded exact watch read")
			}
			if expire {
				p.mu.Lock()
				delete(p.valid, key(invoice))
				p.mu.Unlock()
			}
			if fault {
				return true, errors.New("synthetic read failure")
			}
			return !revoke || method == tron.TRX, nil
		}
		miss := invoice
		miss.TradeID = strings.Repeat("c", 18)
		cancelled, cancel := context.WithCancel(t.Context())
		cancel()
		assertRead := func(ctx context.Context, o orderhttp.TRONInvoice, matched, verified bool, count int) {
			t.Helper()
			gotMatch, gotVerified := p.confirmingRead(ctx, o, ready)
			if gotMatch != matched || gotVerified != verified || calls != count {
				t.Fatalf("hint=(%t,%t), reads=%d; want (%t,%t), reads=%d", gotMatch, gotVerified, calls, matched, verified, count)
			}
		}
		assertRead(t.Context(), miss, false, false, 0)
		assertRead(cancelled, invoice, false, false, 0)
		assertRead(t.Context(), invoice, true, true, 1)
		revoke = true
		assertRead(t.Context(), invoice, true, false, 2)
		assertRead(t.Context(), peer, true, true, 3)
		revoke, fault = false, true
		assertRead(t.Context(), invoice, true, false, 4)
		fault, expire = false, true
		assertRead(t.Context(), invoice, true, false, 5)
		assertRead(t.Context(), invoice, false, false, 5)
	})
}
