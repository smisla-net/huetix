package gateway

import "testing"

func TestCheckoutSupportLifecycleProcessSelection(t *testing.T) {
	for _, tc := range []struct {
		name, lifecycle, receipts           string
		useLifecycle, useReceipts, accepted bool
	}{
		{"legacy", "", "", false, false, true},
		{"legacy explicit off", "0", "", false, false, true},
		{"v2 receipts", "", "1", false, true, true},
		{"v2 receipts still exact", "0", "true", false, false, true},
		{"v3 only", "1", "0", true, false, true},
		{"mixed refused", "1", "1", false, false, false},
		{"noncanonical refused", "true", "", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b, ok := selectCheckoutSupportExtras(tc.lifecycle, tc.receipts)
			if a != tc.useLifecycle || b != tc.useReceipts || ok != tc.accepted {
				t.Fatal("incorrect profile selection")
			}
		})
	}
	// Installation OFF must not inspect storage, receipt or lifecycle flags.
	for _, flag := range []string{"", "0"} {
		cfg, inst, err := ConfigureCheckoutSupportProcess(t.Context(), nil, HTTPConfig{}, func(key string) string {
			if key != checkoutSupportOptIn {
				t.Fatal("OFF inspected extra configuration")
			}
			return flag
		})
		if err != nil || inst != nil || cfg.CheckoutSupport != nil {
			t.Fatal("OFF selected checkout support")
		}
	}
	// Explicit mixed selection stops before it tries to identify any socket or DB.
	cfg, inst, err := ConfigureCheckoutSupportProcess(t.Context(), nil, HTTPConfig{}, func(key string) string {
		switch key {
		case checkoutSupportOptIn, checkoutSupportLifecycle, checkoutSupportReadV2:
			return "1"
		default:
			t.Fatal("mixed selection inspected storage")
			return ""
		}
	})
	if err != errCheckoutSupportWebAdmission || inst != nil || cfg.CheckoutSupport != nil {
		t.Fatal("mixed selection admitted")
	}
}
