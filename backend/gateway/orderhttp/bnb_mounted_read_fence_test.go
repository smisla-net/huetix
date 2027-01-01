package orderhttp

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

// Only the legacy read outcome is substituted. BNB classification and
// response authorization stay in the real mounted handler.
type bnbReadFenceLegacy struct {
	*fixture
	err error
}

func (s bnbReadFenceLegacy) GetByTradeID(context.Context, string) (orderstore.Order, error) {
	return orderstore.Order{}, s.err
}

func (s bnbReadFenceLegacy) ReadProjectOrder(context.Context, string, string) (orderstore.HistoryOrder, error) {
	return orderstore.HistoryOrder{}, s.err
}

func TestBNBMountedReadRoutesFailClosed(t *testing.T) {
	a := bnbHTTPFixture(t)
	a.PaymentURL = checkoutOrigin + checkoutPrefix + a.TradeID
	ownerPath := func(project string) string {
		return ownerOrigin + "/api/admin/projects/" + project + "/orders/" + a.TradeID
	}
	buyerBody := `{"trade_id":"` + a.TradeID + `"}`
	for _, tc := range []struct {
		name, method, url, body string
		headers                 map[string]string
		project, storedMethod   string
		legacyErr               error
		revokeOnNativeRead      bool
		status, reads, checks   int
	}{
		{name: "owner admitted before and after the native read", method: http.MethodGet, url: ownerPath(bnbProjectA),
			headers: map[string]string{"X-Huetix-CSRF": "fixture"}, project: bnbProjectA, storedMethod: bnbsource.Method,
			status: 200, reads: 2, checks: 2},
		{name: "owner session revoked during native read", method: http.MethodGet, url: ownerPath(bnbProjectA),
			headers: map[string]string{"X-Huetix-CSRF": "fixture"}, project: bnbProjectA, storedMethod: bnbsource.Method,
			revokeOnNativeRead: true, status: 403, reads: 2, checks: 2},
		{name: "foreign projection never leaves mounted owner route", method: http.MethodGet, url: ownerPath(bnbProjectB),
			headers: map[string]string{"X-Huetix-CSRF": "fixture"}, project: bnbProjectB, storedMethod: bnbsource.Method,
			status: 503, reads: 2, checks: 1},
		{name: "owner timeout is not a clean legacy miss", method: http.MethodGet, url: ownerPath(bnbProjectA),
			headers: map[string]string{"X-Huetix-CSRF": "fixture"}, project: bnbProjectA,
			legacyErr: context.DeadlineExceeded, status: 503, checks: 1},
		{name: "buyer timeout is not a clean legacy miss", method: http.MethodPost, url: checkoutOrigin + infoPath,
			body: buyerBody, headers: map[string]string{"Content-Type": "application/json", "Origin": checkoutOrigin},
			legacyErr: context.DeadlineExceeded, status: 503},
		{name: "unknown stored method cannot fall through to BNB checkout", method: http.MethodGet,
			url: checkoutOrigin + checkoutPrefix + a.TradeID, storedMethod: "future.unknown", status: 503, reads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads, checks := 0, 0
			revoked := false
			db := sql.OpenDB(bnbSeamConnector{query: func(q string, args []driver.NamedValue) (driver.Rows, error) {
				reads++
				if len(args) != 2 || args[0].Value != tc.project || args[1].Value != a.TradeID {
					t.Fatal("native read lost the requested project/trade scope")
				}
				switch {
				case strings.HasPrefix(q, "SELECT method FROM "):
					return &bnbSeamRows{width: 1, data: [][]driver.Value{{tc.storedMethod}}}, nil
				case strings.Contains(q, "method='bsc.bnb'"):
					if tc.storedMethod != bnbsource.Method {
						t.Fatal("unsupported method reached the typed projection")
					}
					revoked = tc.revokeOnNativeRead
					row := nativeSeamValues(a) // For B, deliberately return A's row to exercise the response fence.
					return &bnbSeamRows{width: len(row), data: [][]driver.Value{row}}, nil
				default:
					t.Fatal("unexpected native read")
					return nil, nil
				}
			}})
			t.Cleanup(func() { _ = db.Close() })
			legacy := bnbReadFenceLegacy{fixture: &fixture{}, err: tc.legacyErr}
			if legacy.err == nil {
				legacy.err = orderstore.ErrMissing
			}
			h, err := New(Config{
				CheckoutOrigin: checkoutOrigin, OwnerOrigin: ownerOrigin, Store: legacy,
				BNB:                     &BNBDispatch{Reader: BNBSQLReader{DB: db}},
				MerchantProject:         legacy.merchantProject,
				AuthorizeMerchantCreate: func(context.Context, *sql.Tx, string, string) error { return owner.ErrUnauthorized },
				AuthorizeOwnerCreate:    func(context.Context, *sql.Tx, *http.Request, string) error { return owner.ErrUnauthorized },
				OwnerProject: func(r *http.Request, project string) error {
					checks++
					if r.Header.Get("X-Huetix-CSRF") != "fixture" || revoked || project != tc.project {
						return owner.ErrUnauthorized
					}
					return nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			e := gin.New()
			h.Mount(e)
			result := request(t, e, tc.method, tc.url, tc.body, tc.headers, tc.status)
			if reads != tc.reads || checks != tc.checks || result.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("wrong read/auth fence: reads %d, authorizations %d", reads, checks)
			}
			body := result.Body.String()
			if tc.status == 200 {
				if !strings.Contains(body, `"project_id":"`+bnbProjectA+`"`) ||
					!strings.Contains(body, `"amount_raw":"`+a.Amount.PayableWei+`"`) {
					t.Fatal("admitted owner did not receive the selected native row")
				}
				return
			}
			for _, saved := range []string{`"data":`, a.ProjectID, a.Recipient, a.Amount.PayableWei, a.PaymentURL} {
				if strings.Contains(body, saved) {
					t.Fatal("refused read disclosed native order data")
				}
			}
		})
	}
}
