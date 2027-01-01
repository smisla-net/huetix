package orderhttp

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

type bnbSeamQuery func(string, []driver.NamedValue) (driver.Rows, error)
type bnbSeamConn struct{ query bnbSeamQuery }

func (c bnbSeamConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected prepare")
}
func (c bnbSeamConn) Close() error              { return nil }
func (c bnbSeamConn) Begin() (driver.Tx, error) { return nil, errors.New("unexpected transaction") }
func (c bnbSeamConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	return c.query(q, args)
}

type bnbSeamConnector struct{ query bnbSeamQuery }

func (c bnbSeamConnector) Connect(context.Context) (driver.Conn, error) {
	return bnbSeamConn{c.query}, nil
}
func (c bnbSeamConnector) Driver() driver.Driver            { return c }
func (c bnbSeamConnector) Open(string) (driver.Conn, error) { return bnbSeamConn{c.query}, nil }

type bnbSeamRows struct {
	data  [][]driver.Value
	width int
}

func (r *bnbSeamRows) Columns() []string { return make([]string, r.width) }
func (r *bnbSeamRows) Close() error      { return nil }
func (r *bnbSeamRows) Next(dest []driver.Value) error {
	if len(r.data) == 0 {
		return io.EOF
	}
	copy(dest, r.data[0])
	r.data = r.data[1:]
	return nil
}
func nativeSeamValues(o bnbstore.Invoice) []driver.Value {
	return []driver.Value{o.TradeID, o.ProjectID, o.ExternalOrderID, o.Method, o.Recipient, o.ChainID, int64(5),
		int64(1), o.PaymentURL, o.CreatedAt, o.ExpiresAt, o.Status, o.Terms.PriceUSD, o.Terms.RateUSDPerBNB, o.Terms.QuoteSourceVersion,
		o.Terms.AmountPolicy, o.Terms.QuoteObservedAt, o.Amount.BaseBNB, o.Amount.AdjustmentBNB, o.Amount.PayableBNB,
		o.Amount.BaseWei, o.Amount.AdjustmentWei, o.Amount.PayableWei, o.CallbackProfile}
}

func TestBNBReadOnlySQLMethodFirstAndProjectKeyset(t *testing.T) {
	a := bnbHTTPFixture(t)
	calls := 0
	db := sql.OpenDB(bnbSeamConnector{query: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		calls++
		if strings.Contains(q, "SELECT method FROM") {
			if len(args) != 2 || args[0].Value != bnbProjectA {
				t.Fatalf("wrong scope: %#v", args)
			}
			method := "bsc.bnb"
			if args[1].Value == "legacy" {
				method = "usdt.bep20"
			}
			return &bnbSeamRows{width: 1, data: [][]driver.Value{{method}}}, nil
		}
		if !strings.Contains(q, "method='bsc.bnb' AND chain_id=56 AND token_contract IS NULL") {
			t.Fatalf("typed read is not pinned before selection: %s", q)
		}
		if strings.Contains(q, "ORDER BY") {
			if !strings.Contains(q, "project_id=$1") || !strings.Contains(q, "(created_at,trade_id)<($2,$3::text)") ||
				args[0].Value != bnbProjectA || args[3].Value != int64(2) {
				t.Fatalf("native page not project/cursor qualified: %s %#v", q, args)
			}
			first := nativeSeamValues(a)
			second := nativeSeamValues(a)
			first[0], second[0] = bnbTradeB, bnbTradeA
			return &bnbSeamRows{width: len(first), data: [][]driver.Value{first, second}}, nil
		}
		if !strings.Contains(q, "project_id=$1 AND external_order_id=$2") || args[0].Value != bnbProjectA {
			t.Fatalf("native detail read lost tenant scope: %s %#v", q, args)
		}
		v := nativeSeamValues(a)
		return &bnbSeamRows{width: len(v), data: [][]driver.Value{v}}, nil
	}})
	defer db.Close()
	ctx := context.Background()
	reader := BNBSQLReader{DB: db}
	if _, handled, _ := resolveBNBOrder(ctx, reader, bnbProjectA, "legacy", false); handled || calls != 1 {
		t.Fatal("legacy request must never scan native or nullable fields")
	}
	quote, handled, status := resolveBNBOrder(ctx, reader, bnbProjectA, bnbRef, false)
	if !handled || status != 200 || calls != 3 || quote.Amount.PayableWei != "16670000000000" || quote.ProjectID != bnbProjectA {
		t.Fatalf("wrong native lookup: %+v %t %d", quote, handled, status)
	}
	orders, next, err := reader.ListProjectNative(ctx, bnbProjectA, 1, nil)
	if err != nil || len(orders) != 1 || next == nil || next.TradeID != bnbTradeB || orders[0].ProjectID != bnbProjectA {
		t.Fatalf("unexpected page/cursor: %+v %+v %v", orders, next, err)
	}
	before := calls
	if _, handled, status := resolveBNBOrder(ctx, reader, "", bnbRef, false); !handled || status != 404 || calls != before {
		t.Fatal("unscoped reference must be rejected before a database read")
	}
}

type bnbReadSeamFixture func(context.Context, string, string, bool) (string, bnbstore.Invoice, error)

func (f bnbReadSeamFixture) Lookup(c context.Context, p, key string, exact bool) (string, bnbstore.Invoice, error) {
	return f(c, p, key, exact)
}

// This deliberately mounts only on a test-owned router. It provides a
// working typed caller before production shared handler changes, not
// evidence of automatic BNB product routing or a PostgreSQL scenario.
func TestBNBReadSeamMountedBuyerAndAuthenticatedOwner(t *testing.T) {
	a := bnbHTTPFixture(t)
	reader := bnbReadSeamFixture(func(_ context.Context, scope, key string, byTrade bool) (string, bnbstore.Invoice, error) {
		return "bsc.bnb", a, nil // deliberately untrusted fake: Resolve must check exact scope again
	})
	h := &Handler{config: Config{CheckoutOrigin: checkoutOrigin, OwnerOrigin: ownerOrigin}}
	e := gin.New()
	e.POST(infoPath, func(c *gin.Context) {
		privacy(c)
		if !h.admit(c.Request, checkoutOrigin, false) {
			c.Status(404)
			return
		}
		fields, ok := stringFields(c, 512, "trade_id")
		if !ok {
			c.Status(400)
			return
		}
		o, handled, status := resolveBNBOrder(c.Request.Context(), reader, "", fields["trade_id"], true)
		if !handled {
			c.Status(404)
			return
		}
		if status != 200 {
			c.Status(status)
			return
		}
		data, ok := bnbBuyerWire(fields["trade_id"], o)
		if !ok {
			c.Status(503)
			return
		}
		c.JSON(200, gin.H{"status_code": 200, "message": "success", "data": data, "request_id": ""})
	})
	e.GET("/api/admin/projects/:project_id/orders/:trade_id", func(c *gin.Context) {
		privacy(c)
		p, trade := c.Param("project_id"), c.Param("trade_id")
		if !h.admit(c.Request, ownerOrigin, false) {
			c.Status(404)
			return
		}
		if c.Request.Header.Get("X-Huetix-CSRF") != "fixture-owner" {
			c.Status(403)
			return
		}
		o, handled, status := resolveBNBOrder(c.Request.Context(), reader, p, trade, true)
		if !handled {
			c.Status(404)
			return
		}
		if status != 200 {
			c.Status(status)
			return
		}
		item, ok := h.bnbOwnerHistory(p, trade, "not_started", o)
		if !ok {
			c.Status(503)
			return
		}
		c.JSON(200, gin.H{"code": 200, "data": item})
	})
	ownerA := ownerOrigin + "/api/admin/projects/" + bnbProjectA + "/orders/" + bnbTradeA
	ownerB := ownerOrigin + "/api/admin/projects/" + bnbProjectB + "/orders/" + bnbTradeA
	heads := map[string]string{"X-Huetix-CSRF": "fixture-owner"}
	request(t, e, http.MethodGet, ownerA, "", nil, 403)
	request(t, e, http.MethodGet, ownerB, "", heads, 503)
	request(t, e, http.MethodGet, ownerA, "", heads, 200)
	infoHeads := map[string]string{"Content-Type": "application/json"}
	data := request(t, e, http.MethodPost, checkoutOrigin+infoPath, `{"trade_id":"`+bnbTradeA+`"}`, infoHeads, 200)
	for _, field := range []string{`"trade_type":"bsc.bnb"`, `"actual_amount_raw":"16670000000000"`, `"token_contract":null`} {
		if !bytes.Contains(data.Body.Bytes(), []byte(field)) {
			t.Fatal(data.Body.String())
		}
	}
	request(t, e, http.MethodPost, checkoutOrigin+infoPath, `{"trade_id":"`+bnbTradeB+`"}`, infoHeads, 503)
	stock, _ := buildEngine(t)
	request(t, stock, http.MethodGet, ownerOrigin+"/api/admin/projects/"+projectA+"/bnb-readiness", "", nil, 404)
	if _, handled, _ := resolveBNBOrder(context.Background(), nil, "", bnbTradeA, true); handled {
		t.Fatal("no injected typed reader must leave the old catalog untouched")
	}
}

func TestBNBReadSeamWithMountedEthereumBuyer(t *testing.T) {
	a := bnbHTTPFixture(t)
	a.PaymentURL = checkoutOrigin + checkoutPrefix + a.TradeID

	for _, tc := range []struct {
		method                string
		contract, quote       string
		wantHTTP, wantBNBRead int
	}{
		{ethrail.USDT, ethrail.USDTContract, ethrail.USDTQuote, 200, 0},
		{ethrail.USDC, ethrail.USDCContract, ethrail.USDCQuote, 200, 0},
		{bnbsource.Method, "", "", 200, 2},
		{"ethereum.erc20", "", "", 503, 0}, // create alias is not a stored method
		{"future.unknown", "", "", 503, 0},
	} {
		t.Run(tc.method, func(t *testing.T) {
			now := time.Now().UTC().Truncate(time.Second)
			raw, display, err := ethrail.Recipient("0x" + strings.Repeat("12", 20))
			if err != nil {
				t.Fatal(err)
			}
			o := TRONInvoice{
				ProjectID: a.ProjectID, ExternalOrderID: a.ExternalOrderID, TradeID: a.TradeID,
				Method: tc.method, Network: ethrail.Network, TokenContract: tc.contract,
				Recipient: display, RecipientHex: raw,
				PriceUSD: "0.10", Rate: "1", Base: "0.10", Adjustment: "0.01", Amount: "0.11", Raw: "110000",
				Policy: ethrail.Policy, QuoteSource: tc.quote, Status: "waiting", PaymentURL: a.PaymentURL,
				CreatedAt: now, ExpiresAt: now.Add(20 * time.Minute), QuoteAt: now.Add(-time.Second),
			}
			classifications, nativeReads, ethReads := 0, 0, 0
			db := sql.OpenDB(bnbSeamConnector{query: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				if len(args) != 2 || args[0].Value != "" || args[1].Value != a.TradeID {
					t.Fatalf("wrong buyer scope: %#v", args)
				}
				switch {
				case strings.HasPrefix(q, "SELECT method FROM "):
					classifications++
					return &bnbSeamRows{width: 1, data: [][]driver.Value{{tc.method}}}, nil
				case strings.Contains(q, "method='bsc.bnb' AND chain_id=56 AND token_contract IS NULL"):
					nativeReads++
					v := nativeSeamValues(a)
					return &bnbSeamRows{width: len(v), data: [][]driver.Value{v}}, nil
				default:
					t.Fatalf("unexpected SQL: %s", q)
					return nil, nil
				}
			}})
			t.Cleanup(func() { _ = db.Close() })
			legacy := &fixture{}
			h, err := New(Config{
				CheckoutOrigin: checkoutOrigin, OwnerOrigin: ownerOrigin, Store: legacy,
				BNBRead: &BNBSQLReader{DB: db},
				Ethereum: &TRONDispatch{GetByTrade: func(_ context.Context, trade string) (TRONInvoice, error) {
					if trade != a.TradeID {
						t.Fatal("Ethereum dispatch received wrong trade")
					}
					ethReads++
					return o, nil
				}},
				MerchantProject:         legacy.merchantProject,
				AuthorizeMerchantCreate: func(context.Context, *sql.Tx, string, string) error { return owner.ErrUnauthorized },
				AuthorizeOwnerCreate:    func(context.Context, *sql.Tx, *http.Request, string) error { return owner.ErrUnauthorized },
				OwnerProject:            func(*http.Request, string) error { return owner.ErrUnauthorized },
			})
			if err != nil {
				t.Fatal(err)
			}
			e := gin.New()
			h.Mount(e)
			page := request(t, e, http.MethodGet, a.PaymentURL, "", nil, tc.wantHTTP)
			info := request(t, e, http.MethodPost, checkoutOrigin+infoPath, `{"trade_id":"`+a.TradeID+`"}`, map[string]string{"Content-Type": "application/json"}, tc.wantHTTP)
			wantETH := 0
			if tc.contract != "" {
				wantETH = 2 // checkout and Info independently reach Ethereum
				for _, part := range []string{`"trade_type":"` + tc.method + `"`, `"network":"ethereum-mainnet"`, `"chain_id":1`, `"token_contract":"` + tc.contract + `"`, `"actual_amount_raw":"110000"`, `"address":"` + display + `"`} {
					if !strings.Contains(info.Body.String(), part) {
						t.Fatalf("wrong Ethereum Info: %s", info.Body.String())
					}
				}
			}
			if tc.method == bnbsource.Method && !strings.Contains(info.Body.String(), `"trade_type":"bsc.bnb"`) {
				t.Fatal("BNB was not rendered through its typed handler")
			}
			if tc.wantHTTP == 200 && !strings.HasPrefix(page.Header().Get("Content-Type"), "text/html") {
				t.Fatal("checkout did not return buyer HTML")
			}
			if classifications != 2 || nativeReads != tc.wantBNBRead || ethReads != wantETH {
				t.Fatalf("wrong dispatch: classification=%d BNB=%d ETH=%d", classifications, nativeReads, ethReads)
			}
		})
	}
}

func TestBNBReadSeamDefersCanonicalNativeETH(t *testing.T) {
	// The 36ba rollout does not configure the native Ethereum dispatch, but
	// the BNB method classifier must not claim the canonical persisted method.
	reader := bnbReadSeamFixture(func(context.Context, string, string, bool) (string, bnbstore.Invoice, error) {
		return "ethereum.eth", bnbstore.Invoice{}, nil
	})
	if _, handled, status := resolveBNBOrder(context.Background(), reader, "", bnbTradeA, true); handled || status != 0 {
		t.Fatalf("native ETH was claimed by BNB: handled=%t status=%d", handled, status)
	}
}
