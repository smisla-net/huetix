package orderhttp

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

const (
	manualRUBTestOrigin  = "https://merchant-manual-rub.invalid"
	manualRUBTestProject = "prj_11111111111111111111111111111111"
	manualRUBTestOther   = "prj_22222222222222222222222222222222"
	manualRUBTestRef     = "manual-rub-test-reference"
	manualRUBTestTrade   = "ABCDEFGHIJKLMNOPQR"
	manualRUBTestBody    = `{"external_order_id":"manual-rub-test-reference","trade_type":"usdt.bep20","fiat":"RUB","money":"1000.0"}`
	manualRUBTestHidden  = "synthetic-internal-evidence"
)

type manualRUBHTTPResult struct {
	Code  int                    `json:"code"`
	Data  *fixedFiatMerchantWire `json:"data"`
	Error *struct {
		Code string `json:"code"`
	} `json:"error"`
}

func manualRUBTestSaved() orderstore.FixedFiatSavedRead {
	at := time.Date(2026, 12, 1, 1, 10, 20, 0, time.UTC)
	return orderstore.FixedFiatSavedRead{
		ProjectID: manualRUBTestProject, ExternalOrderID: manualRUBTestRef,
		PaymentURL: manualRUBTestOrigin + checkoutPrefix + manualRUBTestTrade,
		Checkout: fiatorder.CheckoutV2{
			Schema: fiatorder.CheckoutSchemaV2, TradeID: manualRUBTestTrade, Status: "waiting",
			Method: fiatamount.BSCUSDTMethod, ChainID: fiatamount.BSCUSDTChainID, Asset: "USDT",
			TokenContract: fiatamount.BSCUSDTContract, AssetDecimals: fiatamount.BSCUSDTDecimals,
			Fiat: fiatamount.RUB, Money: "1000.00", Minor: "100000", Scale: 2, Rate: "100", RateUnit: "RUB/USDT",
			Recipient: "0x1111111111111111111111111111111111111111", ActualAmount: "10.00", PayableRaw: "10000000000000000000",
			CreatedAt: at, ExpiresAt: at.Add(20 * time.Minute),
		},
	}
}

func TestFixedFiatMerchantCreateV2TransportTLS(t *testing.T) {
	credential := "hxp1_" + base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	authorization := "Bearer " + credential
	for _, tc := range []struct {
		name, path, origin, body, authOverride, extraHeader, extraValue string
		lookupErr, txErr, issueErr, postErr                             error
		created, bypass, wrongTxScope, nilTx, postScopeChanged          bool
		mutate                                                          func(*orderstore.FixedFiatSavedRead)
		httpStatus, lookups, issues, auths                              int
		safeCode                                                        string
	}{
		{name: "new typed v2", created: true, httpStatus: 201, lookups: 2, issues: 1, auths: 1},
		{name: "replay original terms", httpStatus: 200, lookups: 2, issues: 1, auths: 1},
		{name: "legacy path cannot be consumed by this handler", path: MerchantPath, httpStatus: 404},
		{name: "query", path: MerchantFixedFiatPath + "?project=p", httpStatus: 404},
		{name: "wrong origin", origin: "https://foreign.invalid", httpStatus: 404},
		{name: "invalid bearer", authOverride: "Bearer invalid", httpStatus: 401, safeCode: "credential_authentication_failed"},
		{name: "cookie cannot supply merchant scope", extraHeader: "Cookie", extraValue: "__Host-huetix-owner-v1=no", httpStatus: 401, safeCode: "credential_authentication_failed"},
		{name: "forged project header", extraHeader: "X-Project-ID", extraValue: manualRUBTestOther, httpStatus: 401, safeCode: "credential_authentication_failed"},
		{name: "forged project field", body: strings.TrimSuffix(manualRUBTestBody, "}") + `,"project_id":"wrong"}`, httpStatus: 400, safeCode: "invalid_request"},
		{name: "override is not admitted yet", body: strings.TrimSuffix(manualRUBTestBody, "}") + `,"rate":"100"}`, httpStatus: 400, safeCode: "invalid_request"},
		{name: "duplicate price", body: strings.TrimSuffix(manualRUBTestBody, "}") + `,"money":"2"}`, httpStatus: 400, safeCode: "invalid_request"},
		{name: "float not accepted", body: strings.Replace(manualRUBTestBody, `"1000.0"`, "1000.0", 1), httpStatus: 400, safeCode: "invalid_request"},
		{name: "oversize", body: manualRUBTestBody + strings.Repeat(" ", 2048), httpStatus: 400, safeCode: "invalid_request"},
		{name: "zero unsupported", body: strings.Replace(manualRUBTestBody, "1000.0", "0", 1), httpStatus: 400, safeCode: "invalid_request"},
		{name: "overprecision", body: strings.Replace(manualRUBTestBody, "1000.0", "1000.001", 1), httpStatus: 400, safeCode: "invalid_request"},
		{name: "strict RUB only", body: strings.Replace(manualRUBTestBody, "RUB", "USD", 1), httpStatus: 400, safeCode: "invalid_request"},
		{name: "strict BSC USDT only", body: strings.Replace(manualRUBTestBody, "usdt.bep20", "usdt.erc20", 1), httpStatus: 400, safeCode: "invalid_request"},
		{name: "purpose denied before issuer", lookupErr: owner.ErrUnauthorized, httpStatus: 401, lookups: 1, safeCode: "credential_authentication_failed"},
		{name: "authorization infrastructure down", lookupErr: errors.New(manualRUBTestHidden), httpStatus: 503, lookups: 1, safeCode: "order_create_unavailable"},
		{name: "revoke inside issuer", txErr: owner.ErrUnauthorized, httpStatus: 401, lookups: 1, issues: 1, auths: 1, safeCode: "credential_authentication_failed"},
		{name: "different transaction scope", wrongTxScope: true, httpStatus: 503, lookups: 1, issues: 1, safeCode: "order_create_unavailable"},
		{name: "absent transaction", nilTx: true, httpStatus: 503, lookups: 1, issues: 1, safeCode: "order_create_unavailable"},
		{name: "successful reply without transaction authorization suppressed", bypass: true, httpStatus: 503, lookups: 1, issues: 1, safeCode: "order_create_unavailable"},
		{name: "post-commit revoke suppresses details", postErr: owner.ErrUnauthorized, httpStatus: 401, lookups: 2, issues: 1, auths: 1, safeCode: "credential_authentication_failed"},
		{name: "post-commit wrong project", postScopeChanged: true, httpStatus: 503, lookups: 2, issues: 1, auths: 1, safeCode: "order_create_unavailable"},
		{name: "canonical conflict", issueErr: orderstore.ErrIntentConflict, httpStatus: 409, lookups: 1, issues: 1, auths: 1, safeCode: "intent_conflict"},
		{name: "not ready", issueErr: orderstore.ErrPaymentNotReady, httpStatus: 503, lookups: 1, issues: 1, auths: 1, safeCode: "payment_not_ready"},
		{name: "unknown confirmation never gets URL", issueErr: orderstore.ErrCommitUnknown, httpStatus: 503, lookups: 1, issues: 1, auths: 1, safeCode: "order_create_unavailable"},
		{name: "foreign saved project", mutate: func(v *orderstore.FixedFiatSavedRead) { v.ProjectID = manualRUBTestOther }, httpStatus: 503, lookups: 1, issues: 1, auths: 1, safeCode: "order_create_unavailable"},
		{name: "wrong saved reference", mutate: func(v *orderstore.FixedFiatSavedRead) { v.ExternalOrderID = "other" }, httpStatus: 503, lookups: 1, issues: 1, auths: 1, safeCode: "order_create_unavailable"},
		{name: "foreign checkout URL", mutate: func(v *orderstore.FixedFiatSavedRead) { v.PaymentURL = "https://foreign.invalid" }, httpStatus: 503, lookups: 1, issues: 1, auths: 1, safeCode: "order_create_unavailable"},
		{name: "wrong original minor amount", mutate: func(v *orderstore.FixedFiatSavedRead) { v.Checkout.Minor = "1000" }, httpStatus: 503, lookups: 1, issues: 1, auths: 1, safeCode: "order_create_unavailable"},
		{name: "saved USD does not masquerade as RUB", mutate: func(v *orderstore.FixedFiatSavedRead) { v.Checkout.Fiat = fiatamount.USD }, httpStatus: 503, lookups: 1, issues: 1, auths: 1, safeCode: "order_create_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lookups, issues, auths atomic.Int32
			tx := new(sql.Tx) // only an inert argument identity; there is no SQL in this transport test.
			handler := &Handler{config: Config{
				CheckoutOrigin: manualRUBTestOrigin,
				MerchantProject: func(_ context.Context, token string) (string, error) {
					n := lookups.Add(1)
					if token != credential {
						return "", owner.ErrUnauthorized
					}
					if n == 1 && tc.lookupErr != nil {
						return "", tc.lookupErr
					}
					if n == 2 {
						if tc.postErr != nil {
							return "", tc.postErr
						}
						if tc.postScopeChanged {
							return manualRUBTestOther, nil
						}
					}
					return manualRUBTestProject, nil
				},
				AuthorizeMerchantCreate: func(_ context.Context, got *sql.Tx, token, project string) error {
					auths.Add(1)
					if got != tx || token != credential || project != manualRUBTestProject {
						return owner.ErrUnauthorized
					}
					return tc.txErr
				},
			}}
			stock := gin.New()
			// Only this transport case mounts the private seam with fake storage.
			// The production entrypoint cannot accept it as its concrete issuer.
			stock.POST(MerchantFixedFiatPath, func(c *gin.Context) {
				handler.merchantCreateFixedFiat(c, func(ctx context.Context, project string, _ orderstore.ManualRUBIntent, authorize manualRUBCreateAuthorize) (orderstore.FixedFiatSavedRead, bool, error) {
					issues.Add(1)
					v := manualRUBTestSaved()
					if tc.mutate != nil {
						tc.mutate(&v)
					}
					if _, bounded := ctx.Deadline(); !bounded || project != manualRUBTestProject {
						return v, false, orderstore.ErrUnavailable
					}
					scoped, assignedTx := project, tx
					if tc.wrongTxScope {
						scoped = manualRUBTestOther
					}
					if tc.nilTx {
						assignedTx = nil
					}
					if !tc.bypass {
						if err := authorize(ctx, assignedTx, scoped); err != nil {
							return v, false, err
						}
					}
					return v, tc.created, tc.issueErr
				})
			})
			stock.POST(MerchantPath, func(c *gin.Context) {
				handler.merchantCreateFixedFiat(c, nil)
			})
			server := httptest.NewTLSServer(stock)
			defer server.Close()
			path, body, origin, auth := tc.path, tc.body, tc.origin, tc.authOverride
			if path == "" {
				path = MerchantFixedFiatPath
			}
			if body == "" {
				body = manualRUBTestBody
			}
			if origin == "" {
				origin = manualRUBTestOrigin
			}
			if auth == "" {
				auth = authorization
			}
			req, err := http.NewRequest(http.MethodPost, server.URL+path, strings.NewReader(body))
			if err != nil {
				t.Fatal("test request")
			}
			req.Host = strings.TrimPrefix(manualRUBTestOrigin, "https://")
			req.Header.Set("Origin", origin)
			req.Header.Set("Authorization", auth)
			req.Header.Set("Content-Type", "application/json")
			if tc.extraHeader != "" {
				req.Header.Set(tc.extraHeader, tc.extraValue)
			}
			res, err := server.Client().Do(req)
			if err != nil {
				t.Fatal("test TLS")
			}
			defer res.Body.Close()
			payload, err := io.ReadAll(io.LimitReader(res.Body, 8193))
			if err != nil || len(payload) > 8192 || res.StatusCode != tc.httpStatus ||
				res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Referrer-Policy") != "no-referrer" {
				t.Fatalf("response status=%d; want %d", res.StatusCode, tc.httpStatus)
			}
			// Do not print credential, project ID, or even fake evidence.
			for _, secret := range []string{manualRUBTestHidden, credential, manualRUBTestProject, manualRUBTestOther} {
				if strings.Contains(string(payload), secret) {
					t.Fatal("response leaked internal authority")
				}
			}
			if int(lookups.Load()) != tc.lookups || int(issues.Load()) != tc.issues || int(auths.Load()) != tc.auths {
				t.Fatalf("wrong order/number of checks: %d/%d/%d", lookups.Load(), issues.Load(), auths.Load())
			}
			if tc.httpStatus == http.StatusNotFound {
				if len(payload) != 0 {
					t.Fatal("route observation was not neutral")
				}
				return
			}
			var decoded manualRUBHTTPResult
			if err := json.Unmarshal(payload, &decoded); err != nil || decoded.Code != tc.httpStatus {
				t.Fatal("wrong response envelope")
			}
			if tc.httpStatus >= 400 {
				if decoded.Error == nil || decoded.Error.Code != tc.safeCode || decoded.Data != nil ||
					strings.Contains(string(payload), "payment_url") || strings.Contains(string(payload), "recipient") {
					t.Fatal("failed order returned payable details or wrong error")
				}
				return
			}
			v := manualRUBTestSaved()
			if decoded.Error != nil || decoded.Data == nil || decoded.Data.ExternalOrderID != v.ExternalOrderID ||
				decoded.Data.PaymentURL != v.PaymentURL || decoded.Data.CallbackProfile != orderstore.FixedFiatCallbackProfileV2 ||
				decoded.Data.CheckoutV2 != v.Checkout {
				t.Fatal("v2 Create/replay did not return the original saved terms")
			}
		})
	}
}

func TestFixedFiatMerchantCreateWithoutConcretePermitLeavesStockUnchanged(t *testing.T) {
	plain, _ := buildEngine(t)
	routes := plain.Routes()
	foundV1 := false
	for _, route := range routes {
		if route.Method != http.MethodPost {
			continue
		}
		if route.Path == MerchantFixedFiatPath {
			t.Fatal("stock mounted v2 issue without the explicit gate")
		}
		if route.Path == MerchantPath {
			foundV1 = true
		}
	}
	h := &Handler{}
	if !foundV1 || !errors.Is(h.MountFixedFiatMerchantCreate(plain, nil), orderstore.ErrUnavailable) ||
		!errors.Is(h.MountFixedFiatMerchantCreate(plain, new(orderstore.ManualRUBIssuer)), orderstore.ErrUnavailable) ||
		len(plain.Routes()) != len(routes) {
		t.Fatal("nil permit altered existing routes")
	}
}
