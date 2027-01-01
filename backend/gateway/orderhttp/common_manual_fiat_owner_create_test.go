package orderhttp

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

func TestCommonManualFiatOwnerCreateAdapter(t *testing.T) {
	const origin = "https://owner.example.org"
	const body = `{"external_order_id":"` + manualRUBTestRef + `","trade_type":"usdt.bep20","fiat":"JPY","money":"1999"}`
	path := "/api/admin/projects/" + manualRUBTestProject + "/payments/v2"
	h := &Handler{config: Config{OwnerOrigin: origin, CheckoutOrigin: manualRUBTestOrigin}}
	for _, tc := range []struct {
		name, body, code                  string
		created, bearer, noOrigin, skipTx bool
		preErr, txErr, issueErr, postErr  error
		status, reads, writes, txChecks   int
	}{
		{name: "create", created: true, status: 201, reads: 2, writes: 1, txChecks: 1},
		{name: "exact replay", status: 200, reads: 2, writes: 1, txChecks: 1},
		{name: "merchant bearer cannot authorize", bearer: true, status: 403, code: "auth.session_expired"},
		{name: "explicit origin required", noOrigin: true, status: 403, code: "auth.session_expired"},
		{name: "preauth before parsing", body: "{", preErr: owner.ErrUnauthorized, status: 403, reads: 1, code: "auth.session_expired"},
		{name: "foreign project", preErr: owner.ErrNotFound, status: 404, reads: 1, code: "payment_not_available"},
		{name: "rate override rejected", body: strings.TrimSuffix(body, "}") + `,"rate":"1"}`, status: 400, reads: 1, code: "invalid_request"},
		{name: "JPY has no fraction", body: strings.Replace(body, "1999", "1999.01", 1), status: 400, reads: 1, code: "invalid_request"},
		{name: "revoke in tx", txErr: owner.ErrUnauthorized, status: 403, reads: 1, writes: 1, txChecks: 1, code: "auth.session_expired"},
		{name: "missing tx", skipTx: true, status: 503, reads: 1, writes: 1, code: "payment_unconfirmed"},
		{name: "intent conflict", issueErr: orderstore.ErrIntentConflict, status: 409, reads: 1, writes: 1, txChecks: 1, code: "payment_conflict"},
		{name: "unknown commit", issueErr: orderstore.ErrCommitUnknown, status: 503, reads: 1, writes: 1, txChecks: 1, code: "payment_unconfirmed"},
		{name: "postcommit revoke", postErr: owner.ErrUnauthorized, status: 503, reads: 2, writes: 1, txChecks: 1, code: "payment_unconfirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := tc.body
			if value == "" {
				value = body
			}
			r := httptest.NewRequest(http.MethodPost, origin+path, strings.NewReader(value))
			r.Header.Set("Content-Type", "application/json")
			if !tc.noOrigin {
				r.Header.Set("Origin", origin)
			}
			if tc.bearer {
				r.Header.Set("Authorization", "Bearer not-owner-auth")
			}
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = r
			c.Params = gin.Params{{Key: "project_id", Value: manualRUBTestProject}}
			var reads, writes, txChecks int
			var bound *http.Request
			tx := &sql.Tx{} // inert; this leaf test never starts SQL
			h.ownerCreateCommonManualFiat(c, func(ctx context.Context, got *sql.Tx, req *http.Request, project string) error {
				if ctx.Err() != nil || req.Context() != ctx || project != manualRUBTestProject {
					t.Fatal("owner authority received mismatched HTTP context or project")
				}
				if bound == nil {
					bound = req
				} else if bound != req {
					t.Fatal("owner authority request object changed")
				}
				if got != nil {
					txChecks++
					if got != tx {
						t.Fatal("issuer transaction changed")
					}
					return tc.txErr
				}
				reads++
				if reads == 1 {
					return tc.preErr
				}
				return tc.postErr
			}, func(ctx context.Context, project string, in orderstore.ManualFiatIntentV2, authorize manualRUBCreateAuthorize) (orderstore.FixedFiatSavedRead, bool, error) {
				writes++
				if project != manualRUBTestProject || in.Reference() != manualRUBTestRef || in.Original().Currency() != "JPY" ||
					in.Original().Scale() != 0 || in.Original().Minor() != "1999" {
					t.Fatal("issuer intent lost exact original denomination")
				}
				if !tc.skipTx {
					if err := authorize(ctx, tx, project); err != nil {
						return orderstore.FixedFiatSavedRead{}, false, err
					}
				}
				if tc.issueErr != nil {
					return orderstore.FixedFiatSavedRead{}, false, tc.issueErr
				}
				saved := manualRUBTestSaved()
				saved.CallbackProfile = orderstore.FixedFiatCallbackProfileV3
				v := &saved.Checkout
				v.Schema, v.Fiat, v.Scale = fiatorder.ManualCheckoutSchemaV3, "JPY", 0
				v.Money, v.Minor, v.RateUnit = "1999", "1999", "JPY/USDT"
				return saved, tc.created, nil
			})
			c.Writer.WriteHeaderNow()
			if w.Code != tc.status || reads != tc.reads || writes != tc.writes || txChecks != tc.txChecks ||
				w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("owner boundary: code=%d reads=%d writes=%d tx=%d cache=%q", w.Code, reads, writes, txChecks, w.Header().Get("Cache-Control"))
			}
			var reply manualRUBHTTPResult
			if json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Code != tc.status {
				t.Fatal("invalid owner payment envelope")
			}
			if tc.code != "" {
				if reply.Error == nil || reply.Error.Code != tc.code || reply.Data != nil || strings.Contains(w.Body.String(), manualRUBTestTrade) {
					t.Fatal("refusal exposed a checkout or lost its status")
				}
				return
			}
			if reply.Error != nil || reply.Data == nil || reply.Data.Money != "1999" || reply.Data.TradeID != manualRUBTestTrade ||
				reply.Data.PaymentURL != manualRUBTestOrigin+checkoutPrefix+manualRUBTestTrade ||
				reply.Data.CallbackProfile != orderstore.FixedFiatCallbackProfileV3 {
				t.Fatal("owner result did not contain the existing typed invoice")
			}
		})
	}
}
