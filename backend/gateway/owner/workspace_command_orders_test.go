package owner

import (
	"strings"
	"testing"
)

func TestParseCommandOrders(t *testing.T) {
	tests := []struct {
		input, state, query string
		ok                  bool
	}{
		{"/orders", "", "", true},
		{"/orders all A  B", "", "A  B", true},
		{"/orders A  B", "", "A  B", true},
		{"/orders all", "", "", true},
		{"/orders paid", "paid", "", true},
		{"/orders waiting ORD-123", "waiting", "ORD-123", true},
		{"/orders expired Store order 1", "expired", "Store order 1", true},
		{"/orders cancelled", "cancelled", "", true},
		{"/orders ORD-123", "", "ORD-123", true},
		{"/orders all %_'", "", "%_'", true},
		{"/orders paid " + strings.Repeat("x", 129), "", "", false},
		{"/orders \npaid", "", "", false},
		{"/orders \x00", "", "", false},
		{"/orders\xff", "", "", false},
		{"/stats", "", "", false},
	}
	for _, tt := range tests {
		got, ok := parseCommandOrders(tt.input)
		if ok != tt.ok || got.state != tt.state || got.query != tt.query {
			t.Fatalf("input %q: got %+v valid=%t", tt.input, got, ok)
		}
	}
}
