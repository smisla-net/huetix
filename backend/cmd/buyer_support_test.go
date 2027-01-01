package cmd

import (
	"testing"

	"github.com/smisla-net/huetix/backend/gateway"
)

func TestOrdinaryBuyerUISupportRequiresVerifiedOrdinaryInstalledReadOnlyAndAdmittedSupport(t *testing.T) {
	good := gateway.FixedFiatRuntimeManualCommon
	for _, tc := range []struct {
		name                              string
		flag                              string
		schema                            uint32
		profile                           gateway.FixedFiatRuntimeProfile
		firstOwner, writer, support, want bool
	}{
		{"admitted", "1", 22, good, false, false, true, true},
		{"absent", "", 22, good, false, false, true, false},
		{"noncanonical", "true", 22, good, false, false, true, false},
		{"first_owner_unchanged", "1", 22, good, true, false, true, false},
		{"foreign_schema", "1", 21, good, false, false, true, false},
		{"foreign_profile", "1", 22, gateway.FixedFiatRuntimeReadDrain, false, false, true, false},
		{"writer", "1", 22, good, false, true, true, false},
		{"support_refused_or_absent", "1", 22, good, false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ordinaryBuyerUISupportRequested(tc.firstOwner, tc.flag, tc.schema, tc.profile, tc.writer, tc.support)
			if got != tc.want {
				t.Fatalf("want %t, got %t", tc.want, got)
			}
		})
	}
}
