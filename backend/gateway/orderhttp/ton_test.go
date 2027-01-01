package orderhttp

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

func TestTONBuyerAndMerchantExactWire(t *testing.T) {
	stamp := time.Unix(1796304000, 0).UTC()
	a := "UQ" + strings.Repeat("A", 46)
	t0 := &orderstore.TONInvoice{OwnerRaw: "0:" + strings.Repeat("b", 64), Friendly: a, Memo: "42651839",
		RateUSDPerAsset: "3", PayableAmount: "0.333333334", PaymentURI: "ton://transfer/" + a + "?amount=333333334&text=42651839"}
	o := orderstore.Order{TradeID: "ton000000000000001", TON: t0, PayableRaw: "333333334", PriceUSD: "1.00", AmountPolicy: orderstore.TONAmountPolicy, CreatedAt: stamp, ExpiresAt: stamp.Add(20 * time.Minute)}
	for _, state := range []string{"waiting", "paid", "expired", "cancelled"} {
		t.Run(state, func(t *testing.T) {
			o.Status = state
			buf, err := json.Marshal(savedBuyerInfo(o))
			if err != nil {
				t.Fatal(err)
			}
			var d map[string]any
			if err = json.Unmarshal(buf, &d); err != nil {
				t.Fatal(err)
			}
			net, ok := d["network"].(map[string]any)
			if !ok || net["network"] != "ton" || net["crypto"] != "GRAM" || net["name"] != "GRAM (TON)" || d["chain_id"] != nil ||
				d["network_global_id"] != float64(-239) || d["token_contract"] != nil || d["status"] != float64(orderStatus(state)) ||
				d["token"] != t0.Friendly || d["address_raw"] != t0.OwnerRaw || d["decimals"] != float64(9) ||
				d["actual_amount"] != t0.PayableAmount || d["actual_amount_raw"] != o.PayableRaw || d["memo"] != t0.Memo || d["memo_required"] != true ||
				d["payment_uri"] != t0.PaymentURI || d["payment_contract"] != "ton-memo-v1" || d["matching_policy"] != "ton-invoice-memo-v1" {
				t.Fatalf("wrong buyer wire %s", buf)
			}
			for _, k := range []string{"chain_id", "token_contract"} {
				if _, ok := d[k]; !ok {
					t.Fatalf("missing explicit null %q", k)
				}
			}
			m := tonOrderWire(o)
			if m["network"] != "ton-mainnet" || m["amount_raw"] != d["actual_amount_raw"] || m["payment_uri"] != d["payment_uri"] || m["memo"] != d["memo"] {
				t.Fatalf("merchant/buyer inconsistent: %v", m)
			}
		})
	}
	o.TON = nil
	buf, _ := json.Marshal(savedBuyerInfo(o))
	if strings.Contains(string(buf), "memo") || strings.Contains(string(buf), "network_global_id") || strings.Contains(string(buf), "payment_uri") {
		t.Fatalf("BSC wire changed %s", buf)
	}
}

// Exercise the ordinary owner route and Store.Get against SQL-shaped rows.
// The shared in-process driver only supplies rows; no PostgreSQL or listener.
func TestOwnerEvidenceUsesStoredTONRail(t *testing.T) {
	const ref = "same-saved-ref"
	stamp := time.Unix(1796304000, 0).UTC()
	for _, tc := range []struct {
		name, project, method string
		wantStatus, wantReads int
	}{
		{"GRAM", projectA, "ton.gram", 200, 2},
		{"USDT TON", projectA, "usdt.ton", 200, 2},
		{"default BSC stays untyped", projectA, "", 200, 1},
		{"other project denied before lookup", projectB, "usdt.ton", 404, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			db := sql.OpenDB(bnbSeamConnector{query: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				reads++
				if !strings.HasPrefix(q, "SELECT ") || len(args) != 2 || args[0].Value != projectA || args[1].Value != ref {
					t.Fatal("order evidence lost the owner/ref read scope")
				}
				if strings.Contains(q, "chain_id = 56 AND token_contract = ") && strings.Contains(q, "project_id = $1 AND external_order_id = $2") && reads == 1 {
					if tc.method != "" {
						return &bnbSeamRows{width: 21}, nil
					}
					row := []driver.Value{tradeA, projectA, ref, "fixture-recipient", orderstore.TokenContract,
						"1000000000000000000", "1", "1", "1", "0", "1", "fixture", "fixture", "waiting",
						checkoutOrigin + checkoutPrefix + tradeA, int64(56), int64(1), int64(1), stamp, stamp, stamp}
					return &bnbSeamRows{width: len(row), data: [][]driver.Value{row}}, nil
				}
				if reads != 2 || tc.method == "" || !strings.Contains(q, "method IN ('ton.gram','usdt.ton') AND project_id=$1 AND external_order_id=$2") {
					t.Fatal("unexpected order evidence query")
				}
				row := []driver.Value{tradeA, projectA, ref, "1000000", "1", orderstore.TONAmountPolicy, "fixture", "waiting",
					checkoutOrigin + checkoutPrefix + tradeA, int64(1), stamp, stamp, stamp, "fixture-owner", "fixture-friendly",
					"78632105", "1", "1", "ton://fixture", "1", []byte{1}, tc.method, "", ""}
				return &bnbSeamRows{width: len(row), data: [][]driver.Value{row}}, nil
			}})
			t.Cleanup(func() { _ = db.Close() })
			f := &fixture{}
			h, err := New(Config{
				CheckoutOrigin: checkoutOrigin, OwnerOrigin: ownerOrigin,
				Store:                   &orderstore.Store{DB: db, CheckoutOrigin: checkoutOrigin, TONCatalog: true},
				MerchantProject:         f.merchantProject,
				AuthorizeMerchantCreate: func(context.Context, *sql.Tx, string, string) error { return owner.ErrUnauthorized },
				AuthorizeOwnerCreate:    func(context.Context, *sql.Tx, *http.Request, string) error { return owner.ErrUnauthorized },
				OwnerProject: func(r *http.Request, project string) error {
					if r.Header.Get("X-Huetix-CSRF") != "csrf-fixture" {
						return owner.ErrUnauthorized
					}
					if project != projectA {
						return owner.ErrNotFound
					}
					return nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			e := gin.New()
			(&owner.Service{}).Mount(e)
			h.MountOwner(e)
			result := request(t, e, http.MethodGet, ownerOrigin+"/api/admin/projects/"+tc.project+"/order-evidence?external_order_id="+ref, "",
				map[string]string{"Origin": ownerOrigin, "X-Huetix-CSRF": "csrf-fixture"}, tc.wantStatus)
			if reads != tc.wantReads || result.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("unexpected read/cache policy: %d queries, %q", reads, result.Header().Get("Cache-Control"))
			}
			if tc.wantStatus == http.StatusNotFound {
				if result.Body.String() != `{"code":404,"error":{"code":"order_evidence_not_found"}}` {
					t.Fatalf("denied tenant received unexpected evidence: %s", result.Body)
				}
				return
			}
			var got struct {
				Code int               `json:"code"`
				Data map[string]string `json:"data"`
			}
			want := map[string]string{"project_id": projectA, "external_order_id": ref, "trade_id": tradeA,
				"payment_state": "waiting", "delivery_state": "not_started"}
			if tc.method != "" {
				want["trade_type"] = tc.method
			}
			if err = json.Unmarshal(result.Body.Bytes(), &got); err != nil || got.Code != http.StatusOK || !maps.Equal(got.Data, want) {
				t.Fatalf("wrong stored payment evidence: %s", result.Body)
			}
		})
	}
}
