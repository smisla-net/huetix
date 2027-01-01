package owner

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/telegrammanage"
)

func TestTelegramProjectAccessWriteInput(t *testing.T) {
	for _, tc := range []struct {
		name, user, revision string
		permissions          []telegrammanage.Action
		mask                 int16
		valid                bool
	}{
		{"maximum user and revision", "4503599627370495", "9223372036854775807", []telegrammanage.Action{telegrammanage.OrdersRead}, 1, true},
		{"explicit revoke", "9", "0", []telegrammanage.Action{}, 0, true},
		{"separate scopes", "9", "1", []telegrammanage.Action{telegrammanage.MetricsRead, telegrammanage.InvoiceCreate}, 6, true},
		{"omitted revision", "9", "", []telegrammanage.Action{telegrammanage.OrdersRead}, 0, false},
		{"omitted permissions", "9", "0", nil, 0, false},
		{"duplicate", "9", "0", []telegrammanage.Action{telegrammanage.OrdersRead, telegrammanage.OrdersRead}, 0, false},
		{"unknown", "9", "0", []telegrammanage.Action{"wallet.send"}, 0, false},
		{"leading zeros", "09", "0", []telegrammanage.Action{}, 0, false},
		{"non-person zero", "0", "0", []telegrammanage.Action{}, 0, false},
		{"out of range user", "4503599627370496", "0", []telegrammanage.Action{}, 0, false},
		{"overflow revision", "9", "9223372036854775808", []telegrammanage.Action{}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := telegramProjectAccessWriteInput{UserID: tc.user, Expected: tc.revision, Permissions: tc.permissions}
			_, _, mask, valid := input.fields()
			if valid != tc.valid || (valid && mask != tc.mask) {
				t.Fatal("unexpected grant input acceptance or permissions")
			}
		})
	}
}

func TestTelegramProjectAccessCursor(t *testing.T) {
	for _, tc := range []struct {
		suffix string
		cursor int64
		valid  bool
	}{
		{"", 0, true}, {"?after=0", 0, true}, {"?after=50", 50, true},
		{"?", 0, false}, {"?after=00", 0, false}, {"?after=-1", 0, false},
		{"?after=%31", 0, false}, {"?after=1&after=2", 0, false},
		{"?after=4503599627370496", 0, false}, {"?limit=1", 0, false},
	} {
		t.Run(tc.suffix, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/telegram-access"+tc.suffix, nil)
			cursor, valid := telegramProjectAccessCursor(r)
			if valid != tc.valid || valid && cursor != tc.cursor {
				t.Fatal("unexpected cursor")
			}
		})
	}
}
