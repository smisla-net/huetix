package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

// checkStaffInvoice runs against the mounted SDK database, independently of
// the owner cookie. The support-only grant still cannot read any invoice.
func checkStaffInvoice(t *testing.T, route http.Handler, origin, project string, invoice orderstore.Order, call func(string, string, string, any, int, string) *httptest.ResponseRecorder) {
	t.Helper()
	for _, role := range []string{"viewer", "operator", "support"} {
		creation := call(origin, "/api/admin/workspace/staff", http.MethodPost, gin.H{"project": project, "name": "test-" + role, "role": role}, 200, "")
		var issued struct{ Data struct{ Key string } }
		if json.Unmarshal(creation.Body.Bytes(), &issued) != nil || len(issued.Data.Key) != 71 {
			t.Fatal("missing grant")
		}
		raw, _ := json.Marshal(gin.H{"key": issued.Data.Key, "query": ""})
		r := httptest.NewRequest(http.MethodPost, origin+"/api/portal/staff/orders", bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", origin)
		result := httptest.NewRecorder()
		route.ServeHTTP(result, r)
		var read struct {
			Data struct{ Orders []map[string]any }
		}
		if result.Code != 200 || json.Unmarshal(result.Body.Bytes(), &read) != nil || result.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("read as %s returned %d", role, result.Code)
		}
		rows := read.Data.Orders
		if role == "support" {
			if len(rows) != 0 {
				t.Fatal("support received invoice data")
			}
			continue
		}
		if len(rows) != 1 {
			t.Fatalf("expected one ordinary invoice for %s", role)
		}
		row := rows[0]
		expiry, err := time.Parse(time.RFC3339Nano, fmt.Sprint(row["expires"]))
		if err != nil || !expiry.Equal(invoice.ExpiresAt) || row["trade"] != invoice.TradeID || row["amount"] != invoice.PayableUSDT || row["method"] != "usdt.bep20" {
			t.Fatal("staff readback differs from saved invoice")
		}
		for key := range row {
			switch key {
			case "trade", "ref", "method", "state", "created", "expires", "amount", "usd", "adjustment":
			default:
				t.Fatalf("unexpected staff field %q", key)
			}
		}
	}
}
