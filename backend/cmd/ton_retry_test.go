package cmd

import "testing"

func TestGatewayTONRetryPins(t *testing.T) {
	conf := map[string]string{
		"HUETIX_M0_TON_RETRY_DATABASE":     "simple_joined",
		"HUETIX_M0_TON_RETRY_DATABASE_OID": "16387",
		"HUETIX_M0_DATABASE_ROLE":          "runtime",
		"HUETIX_M0_TON_RETRY_BUDGET":       "000000000000000000000000000000a1",
		"HUETIX_M0_TON_RETRY_ANCHOR":       "000000000000000000000000000000a2",
	}
	get := func(k string) string { return conf[k] }
	p, err := gatewayTONRetryPins(get)
	if err != nil || p.DatabaseOID != 16387 || p.Budget[15] != 0xa1 || p.Anchor[15] != 0xa2 || p.Initialize || p.CoreHistory != nil {
		t.Fatalf("unexpected pin parse: %v", err)
	}
	for _, tc := range []struct{ key, value string }{
		{"HUETIX_M0_TON_RETRY_DATABASE_OID", "016387"},
		{"HUETIX_M0_TON_RETRY_DATABASE_OID", "4294967296"},
		{"HUETIX_M0_TON_RETRY_ANCHOR", "000000000000000000000000000000A2"},
		{"HUETIX_M0_TON_RETRY_ANCHOR", "000000000000000000000000000000a1"},
		{"HUETIX_M0_TON_RETRY_BUDGET", "00000000000000000000000000000000"},
		{"HUETIX_M0_DATABASE_ROLE", ""},
	} {
		old := conf[tc.key]
		conf[tc.key] = tc.value
		_, err := gatewayTONRetryPins(get)
		conf[tc.key] = old
		if err == nil {
			t.Fatalf("accepted invalid pin: %s", tc.key)
		}
	}
}
