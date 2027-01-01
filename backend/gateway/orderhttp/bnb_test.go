package orderhttp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

const (
	bnbTradeA        = "111111111111111111"
	bnbTradeB        = "222222222222222222"
	bnbUSDTID        = "333333333333333333"
	bnbProjectA      = "prj_11111111111111111111111111111111"
	bnbProjectB      = "prj_22222222222222222222222222222222"
	bnbRef           = "shared-order"
	bnbWalletA       = "0x1111111111111111111111111111111111111111"
	bnbWalletB       = "0x2222222222222222222222222222222222222222"
	bnbFixtureOrigin = "https://buyer.example.org"
)

func bnbHTTPFixture(t *testing.T) bnbstore.Invoice {
	t.Helper()
	at := time.Date(2026, 12, 4, 5, 45, 0, 0, time.UTC)
	plan, err := bnbstore.PlanBNBAmounts("0.01", bnbstore.NativeQuote{
		Method: bnbsource.Method, RateUSDPerAsset: "600", SourceVersion: bnbstore.NativeQuoteSource, ObservedAt: at.Add(-time.Second),
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	p := plan.Candidates()[0]
	if p.PayableBNB != "0.00001667" || p.PayableWei != "16670000000000" {
		t.Fatal("fixture differs from the real BNB allocator")
	}
	return bnbstore.Invoice{
		TradeID: bnbTradeA, ProjectID: bnbProjectA, ExternalOrderID: bnbRef, Method: bnbsource.Method,
		Recipient: bnbWalletA, Status: "waiting", ChainID: 56, PaymentURL: bnbFixtureOrigin + checkoutPrefix + bnbTradeA,
		CallbackProfile: bnbstore.NativeCallbackProfile, Terms: plan.Terms(), Amount: p,
		CreatedAt: at, ExpiresAt: at.Add(20 * time.Minute),
	}
}

// A test-only reading boundary with method and scope separated from the
// individual views. Production must obtain the method with a qualified
// (trade_id) or (project_id,external_order_id) read before reading rail
// fields; a native/null contract must never be scanned by a chain-56
// legacy USDT getter. No route is registered by the staged code.
type bnbTestCatalog struct {
	tradeMethod func(tradeID string) string
	readBNB     func(tradeID string) bnbstore.Invoice
	readUSDT    func(tradeID string) orderstore.Order
}

func bnbHTTPSBuyer(t *testing.T, catalog bnbTestCatalog) (*httptest.Server, *http.Client) {
	t.Helper()
	h := &Handler{}
	configured := make(chan struct{})
	r := gin.New()
	r.POST(infoPath, func(c *gin.Context) {
		<-configured
		privacy(c)
		if !h.admit(c.Request, h.config.CheckoutOrigin, false) {
			c.Status(http.StatusNotFound)
			return
		}
		fields, ok := stringFields(c, 512, "trade_id")
		id := fields["trade_id"]
		if !ok || !validTradeID(id) {
			c.Status(http.StatusBadRequest)
			return
		}
		var data any
		switch catalog.tradeMethod(id) {
		case bnbsource.Method:
			o, ok := bnbBuyerWire(id, catalog.readBNB(id))
			if !ok {
				c.Status(http.StatusServiceUnavailable)
				return // never guess or fall through to USDT on invalid native data
			}
			data = o
		case "usdt.bep20":
			o := catalog.readUSDT(id)
			if o.TradeID != id || o.TokenContract != orderstore.TokenContract || o.TON != nil {
				c.Status(http.StatusServiceUnavailable)
				return
			}
			data = savedBuyerInfo(o)
		default:
			c.Status(http.StatusNotFound)
			return
		}
		c.JSON(http.StatusOK, gin.H{"status_code": http.StatusOK, "message": "success", "data": data, "request_id": ""})
	})
	s := httptest.NewUnstartedServer(r)
	s.StartTLS()
	h.config.CheckoutOrigin = s.URL
	close(configured)
	t.Cleanup(s.Close)
	return s, s.Client()
}

func bnbBuyerResponse(t *testing.T, server *httptest.Server, client *http.Client, id string, status int) []byte {
	t.Helper()
	r, err := http.NewRequest(http.MethodPost, server.URL+infoPath, strings.NewReader(`{"trade_id":"`+id+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", server.URL)
	res, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != status || res.Header.Get("Cache-Control") != "no-store" || res.TLS == nil {
		t.Fatalf("expected TLS/no-store/HTTP %d, got %d %s (%v)", status, res.StatusCode, b, err)
	}
	return b
}

func TestBNBBuyerHTTPSNativeOnlyAllStates(t *testing.T) {
	original := bnbHTTPFixture(t)
	var current atomic.Value
	current.Store(original)
	s, client := bnbHTTPSBuyer(t, bnbTestCatalog{
		tradeMethod: func(id string) string { return bnbsource.Method },
		readBNB:     func(id string) bnbstore.Invoice { return current.Load().(bnbstore.Invoice) },
		readUSDT:    func(id string) orderstore.Order { panic("native invoice entered legacy ERC-20 lookup") },
	})
	want := map[string]any{
		"trade_id": bnbTradeA, "reselect": false,
		"network":    map[string]any{"network": "bsc", "crypto": "BNB", "name": "BNB (BSC)"},
		"trade_type": "bsc.bnb", "fiat": "USD", "money": "0.01", "token": bnbWalletA,
		"actual_amount": "0.00001667", "actual_amount_raw": "16670000000000", "amount_policy": "bsc-bnb-rounded-up-reserve-v1",
		"created_at": float64(original.CreatedAt.Unix()), "expired_at": float64(original.ExpiresAt.Unix()),
		"created_at_utc": "2026-12-04T05:45:00Z", "expired_at_utc": "2026-12-04T06:05:00Z",
		"chain_id": float64(56), "token_contract": nil, "decimals": float64(18),
	}
	for _, state := range []struct {
		name string
		code float64
	}{{"waiting", 1}, {"paid", 2}, {"expired", 3}, {"cancelled", 4}} {
		t.Run(state.name, func(t *testing.T) {
			next := original
			next.Status = state.name
			current.Store(next)
			want["status"] = state.code
			wire := bnbBuyerResponse(t, s, client, bnbTradeA, 200)
			var actual map[string]any
			if json.Unmarshal(wire, &actual) != nil ||
				!reflect.DeepEqual(actual, map[string]any{"status_code": float64(200), "message": "success", "request_id": "", "data": want}) {
				t.Fatalf("unexpected or private fields, amount, destination or confirmation: %s", wire)
			}
		})
	}
	// Trade B may share a route/rail, but it must never receive A's terms.
	bnbBuyerResponse(t, s, client, bnbTradeB, http.StatusServiceUnavailable)
}

func TestBNBBuyerHTTPSDispatchPreservesStockERC20(t *testing.T) {
	native := bnbHTTPFixture(t)
	badNative := native
	badNative.Amount.PayableWei = "16670000000001"
	var stockReads atomic.Int32
	s, client := bnbHTTPSBuyer(t, bnbTestCatalog{
		tradeMethod: func(id string) string {
			switch id {
			case bnbTradeA:
				return bnbsource.Method
			case bnbUSDTID:
				return "usdt.bep20"
			default:
				return "unknown"
			}
		},
		readBNB: func(id string) bnbstore.Invoice { return badNative },
		readUSDT: func(id string) orderstore.Order {
			stockReads.Add(1)
			return orderstore.Order{TradeID: id, Status: "waiting", Recipient: bnbWalletA, TokenContract: orderstore.TokenContract,
				PriceUSD: "1.00", PayableUSDT: "1.00", PayableRaw: "1000000000000000000", AmountPolicy: "m0-cent-allocation-v1",
				CreatedAt: native.CreatedAt, ExpiresAt: native.ExpiresAt}
		},
	})
	bnbBuyerResponse(t, s, client, bnbTradeA, http.StatusServiceUnavailable)
	bnbBuyerResponse(t, s, client, bnbTradeB, http.StatusNotFound)
	if stockReads.Load() != 0 {
		t.Fatalf("unexpected legacy read while native failed closed: %d", stockReads.Load())
	}
	wire := bnbBuyerResponse(t, s, client, bnbUSDTID, http.StatusOK)
	if stockReads.Load() != 1 || !bytes.Contains(wire, []byte(`"trade_type":"usdt.bep20"`)) ||
		bytes.Contains(wire, []byte(`"token_contract":null`)) || bytes.Contains(wire, []byte(`"bsc.bnb"`)) {
		t.Fatalf("wrong stock routing: %s (%d)", wire, stockReads.Load())
	}
}

func TestBNBMerchantAndOwnerWireRejectCrossScope(t *testing.T) {
	h := &Handler{config: Config{CheckoutOrigin: bnbFixtureOrigin}}
	a := bnbHTTPFixture(t)
	b := a
	b.ProjectID, b.TradeID, b.Recipient, b.PaymentURL = bnbProjectB, bnbTradeB, bnbWalletB, bnbFixtureOrigin+checkoutPrefix+bnbTradeB
	for _, o := range []bnbstore.Invoice{a, b} {
		m, ok := h.bnbMerchantWire(o.ProjectID, bnbRef, o)
		created, cOK := h.bnbOwnerCreate(o.ProjectID, bnbRef, o)
		post, pOK := h.bnbMerchantCreateWire(o.ProjectID, bnbRef, o)
		history, hOK := h.bnbOwnerHistory(o.ProjectID, o.TradeID, "not_started", o)
		g, _ := json.Marshal(m)
		p, _ := json.Marshal(post)
		if !ok || !cOK || !pOK || !hOK || m.Address != o.Recipient || m.ChainID != 56 || m.Decimals != 18 ||
			m.TokenContract != nil || m.AmountRaw != "16670000000000" || m.RateUnit != "USD/BNB" ||
			created.CheckoutURL != o.PaymentURL || history.ProjectID != o.ProjectID || history.Address != o.Recipient ||
			history.AmountRaw != m.AmountRaw || history.CheckoutURL == nil || *history.CheckoutURL != o.PaymentURL ||
			!bytes.Contains(g, []byte(`"token_contract":null`)) || bytes.Contains(g, []byte(`"received_amount"`)) ||
			!bytes.Contains(p, []byte(`"received_amount":null`)) || bytes.Contains(p, []byte(o.CallbackProfile)) {
			t.Fatalf("incorrect or private BNB projection: %s ; %s ; %+v", g, p, history)
		}
	}
	if _, ok := h.bnbMerchantWire(bnbProjectA, bnbRef, b); ok {
		t.Fatal("merchant A received matching external ID from B")
	}
	if _, ok := h.bnbOwnerCreate(bnbProjectA, "unrelated", a); ok {
		t.Fatal("owner got different external ID")
	}
	if _, ok := h.bnbOwnerHistory(bnbProjectA, "", "not_started", b); ok {
		t.Fatal("B leaked onto A list")
	}
	if _, ok := h.bnbOwnerHistory(bnbProjectA, bnbTradeB, "not_started", a); ok {
		t.Fatal("wrong trade leaked into owner detail")
	}
	if _, ok := h.bnbOwnerHistory(bnbProjectA, bnbTradeA, "acknowledged", a); ok {
		t.Fatal("invented credit for unpaid row")
	}
	paid := a
	paid.Status = "paid"
	history, ok := h.bnbOwnerHistory(bnbProjectA, bnbTradeA, "retry", paid)
	if !ok || history.PaymentState != "paid" || history.DeliveryState != "retry" {
		t.Fatal("Paid conflated with webhook ack")
	}
	a.PaymentURL = "https://retired.example.org" + checkoutPrefix + a.TradeID
	if _, ok := h.bnbOwnerCreate(bnbProjectA, bnbRef, a); ok {
		t.Fatal("retired checkout returned on create")
	}
	history, ok = h.bnbOwnerHistory(bnbProjectA, bnbTradeA, "not_started", a)
	if !ok || history.CheckoutURL != nil {
		t.Fatal("retired checkout should become null without deleting owner history")
	}
}

// This verifies the existing HTTP mapping and where it occurs relative to
// typed field lookup. The database conflict itself is proven by the issuer
// suite, not by this mock catalog.
func TestBNBCrossRailIntentConflictMapsBeforeLegacyLookup(t *testing.T) {
	catalog := map[string]string{bnbProjectA + "|" + bnbRef: bnbsource.Method, bnbProjectB + "|" + bnbRef: "usdt.bep20"}
	dispatch := func(project, ref, incoming string) error {
		stored, ok := catalog[project+"|"+ref]
		if !ok {
			return orderstore.ErrMissing
		}
		if stored != incoming {
			return orderstore.ErrIntentConflict
		}
		return nil
	}
	for _, q := range []struct{ project, method string }{{bnbProjectA, "usdt.bep20"}, {bnbProjectA, "usdc.bep20"},
		{bnbProjectA, "ton.gram"}, {bnbProjectB, bnbsource.Method}} {
		status, code := createError(dispatch(q.project, bnbRef, q.method))
		if status != http.StatusConflict || code != "intent_conflict" {
			t.Fatalf("rail collision was not explicit HTTP 409: %s %d %s", q.method, status, code)
		}
	}
	if !errors.Is(dispatch("prj_"+strings.Repeat("a", 32), bnbRef, bnbsource.Method), orderstore.ErrMissing) ||
		dispatch(bnbProjectA, bnbRef, bnbsource.Method) != nil || dispatch(bnbProjectB, bnbRef, "usdt.bep20") != nil {
		t.Fatal("global external reference incorrectly usable without its own project")
	}
}

func TestBNBProjectionRejectsRailAndMoneyDrift(t *testing.T) {
	for name, patch := range map[string]func(*bnbstore.Invoice){
		"wrong method":             func(o *bnbstore.Invoice) { o.Method = "usdt.bep20" },
		"wrong chain":              func(o *bnbstore.Invoice) { o.ChainID = 1 },
		"zero address":             func(o *bnbstore.Invoice) { o.Recipient = "0x" + strings.Repeat("0", 40) },
		"known ERC20 token":        func(o *bnbstore.Invoice) { o.Recipient = orderstore.TokenContract },
		"leading zero wei":         func(o *bnbstore.Invoice) { o.Amount.PayableWei = "0" + o.Amount.PayableWei },
		"non-canonical spot price": func(o *bnbstore.Invoice) { o.Terms.RateUSDPerBNB = "6e2" },
		"unknown policy":           func(o *bnbstore.Invoice) { o.Terms.AmountPolicy = "legacy-half-up18" },
		"foreign source":           func(o *bnbstore.Invoice) { o.Terms.QuoteSourceVersion = "other-source" },
		"wrong callback profile":   func(o *bnbstore.Invoice) { o.CallbackProfile = "" },
		"fake confirming":          func(o *bnbstore.Invoice) { o.Status = "confirming" },
		"broken window":            func(o *bnbstore.Invoice) { o.ExpiresAt = o.CreatedAt },
		"one wei violates original quantum": func(o *bnbstore.Invoice) {
			o.Amount.PayableBNB, o.Amount.PayableWei = "0.000016670000000001", "16670000000001"
		},
		"overflow uint256": func(o *bnbstore.Invoice) {
			o.Amount.PayableBNB, o.Amount.PayableWei =
				"115792089237316195423570985008687907853269984665640564039458",
				"115792089237316195423570985008687907853269984665640564039458000000000000000000"
		},
	} {
		t.Run(name, func(t *testing.T) {
			o := bnbHTTPFixture(t)
			patch(&o)
			if _, ok := bnbBuyerWire(o.TradeID, o); ok {
				t.Fatal("invalid saved BNB produced a payable buyer projection")
			}
		})
	}
}

func TestBNBCheckoutHTTPSJSONToNativeQR(t *testing.T) {
	o := bnbHTTPFixture(t)
	var current atomic.Value
	current.Store(o)
	s, client := bnbHTTPSBuyer(t, bnbTestCatalog{
		tradeMethod: func(string) string { return bnbsource.Method },
		readBNB:     func(string) bnbstore.Invoice { return current.Load().(bnbstore.Invoice) },
		readUSDT:    func(string) orderstore.Order { panic("native QR cannot use USDT path") },
	})
	for _, state := range []string{"waiting", "paid", "expired", "cancelled"} {
		t.Run(state, func(t *testing.T) {
			next := o
			next.Status = state
			current.Store(next)
			checkBSCBuyerQR(t, "bsc.bnb", state, bnbBuyerResponse(t, s, client, bnbTradeA, 200))
		})
	}
}
