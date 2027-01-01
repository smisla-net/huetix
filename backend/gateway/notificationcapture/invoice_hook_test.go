package notificationcapture

import (
	"strings"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/database"
)

func TestInstalledInvoiceHookUnderlyingFunctionBody(t *testing.T) {
	const want = "9cc84f26c41c202eab4bfec7e66b0ae2b9e5dde71eb35d6fc0207103b19f635a"
	if got, ok := captureSourceBodySHA(); !ok || got != want {
		t.Fatal("unexpected exact project capture function body")
	}
	if _, err := CheckInvoiceCreatedHookInstalled(t.Context(), nil, "huetix_runtime"); err != errInvoiceHookInstalled {
		t.Fatal("nil snapshot must not return the absent-hook result")
	}
}

// Run the tagged PostgreSQL fixture for a full catalog and role check.
func TestInvoiceHookUsesRuntimeReleasePolicy(t *testing.T) {
	if strings.Count(invoiceCreatedHookInstalledSQL, database.SupportedPostgreSQL18SQL) != 1 ||
		strings.Contains(strings.Replace(invoiceCreatedHookInstalledSQL, database.SupportedPostgreSQL18SQL, "", 1), "server_version") {
		t.Fatal("invoice hook must use only the shared runtime release policy")
	}
}
