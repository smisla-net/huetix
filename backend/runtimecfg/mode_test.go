package runtimecfg

import "testing"

func TestInjectedBuildRevision(t *testing.T) {
	previous := buildRevision
	defer func() { buildRevision = previous }()
	good := "0123456789abcdef0123456789abcdef01234567"
	for _, bad := range []string{"", "unknown", good + "-dirty", "0123456789ABCDEF0123456789ABCDEF01234567"} {
		if validRevision(bad) {
			t.Fatalf("accepted invalid revision %q", bad)
		}
	}
	buildRevision = good
	if BuildID() != good {
		t.Fatal("validated injected SHA missing")
	}
}

func TestPublicSourceRevisionRequiresMatchingBuildOptIn(t *testing.T) {
	previousBuild, previousPin := buildRevision, publicSourceRevision
	t.Cleanup(func() { buildRevision, publicSourceRevision = previousBuild, previousPin })
	const pin = "0123456789abcdef0123456789abcdef01234567"
	zero := "0000000000000000000000000000000000000000"
	upper := "0123456789ABCDEF0123456789ABCDEF01234567"
	for _, tc := range []struct{ build, optIn, want string }{
		{pin, "", ""},
		{"", pin, ""},
		{pin, "1123456789abcdef0123456789abcdef01234567", ""},
		{zero, zero, ""},
		{upper, upper, ""},
		{pin + "-dirty", pin + "-dirty", ""},
		{pin, pin, pin},
	} {
		buildRevision, publicSourceRevision = tc.build, tc.optIn
		if got := PublicSourceRevision(); got != tc.want {
			t.Errorf("build %q and pin %q: got %q, want %q", tc.build, tc.optIn, got, tc.want)
		}
	}
}
