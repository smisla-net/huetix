package runtimecfg

import (
	"runtime/debug"
	"testing"
)

func TestBuildIDFromVCSStrictProvenance(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	rev := func(value string) debug.BuildSetting { return debug.BuildSetting{Key: "vcs.revision", Value: value} }
	mod := func(value string) debug.BuildSetting { return debug.BuildSetting{Key: "vcs.modified", Value: value} }
	tests := []struct {
		name     string
		settings []debug.BuildSetting
		want     string
	}{
		{"clean", []debug.BuildSetting{rev(sha), mod("false")}, sha},
		{"dirty", []debug.BuildSetting{rev(sha), mod("true")}, sha + "-dirty"},
		{"out of order", []debug.BuildSetting{mod("false"), rev(sha)}, sha},
		{"unrelated metadata", []debug.BuildSetting{{Key: "-ldflags", Value: "synthetic"}, rev(sha), mod("false")}, sha},
		{"empty", nil, "unknown"},
		{"missing revision", []debug.BuildSetting{mod("false")}, "unknown"},
		{"missing modified", []debug.BuildSetting{rev(sha)}, "unknown"},
		{"empty revision", []debug.BuildSetting{rev(""), mod("false")}, "unknown"},
		{"null revision", []debug.BuildSetting{rev("0000000000000000000000000000000000000000"), mod("false")}, "unknown"},
		{"null dirty revision", []debug.BuildSetting{rev("0000000000000000000000000000000000000000"), mod("true")}, "unknown"},
		{"short revision", []debug.BuildSetting{rev(sha[:39]), mod("false")}, "unknown"},
		{"uppercase revision", []debug.BuildSetting{rev("0123456789ABCDEF0123456789ABCDEF01234567"), mod("false")}, "unknown"},
		{"dirty suffix as revision", []debug.BuildSetting{rev(sha + "-dirty"), mod("false")}, "unknown"},
		{"duplicate revision", []debug.BuildSetting{rev(sha), mod("false"), rev(sha)}, "unknown"},
		{"conflicting revision", []debug.BuildSetting{rev(sha), mod("false"), rev("ffffffffffffffffffffffffffffffffffffffff")}, "unknown"},
		{"empty modified", []debug.BuildSetting{rev(sha), mod("")}, "unknown"},
		{"ambiguous modified", []debug.BuildSetting{rev(sha), mod("True")}, "unknown"},
		{"duplicate modified", []debug.BuildSetting{rev(sha), mod("false"), mod("false")}, "unknown"},
		{"conflicting modified", []debug.BuildSetting{rev(sha), mod("false"), mod("true")}, "unknown"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildIDFromVCS(tc.settings); got != tc.want {
				t.Fatalf("provenance diagnostic = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBuildIDInjectedRevisionFailsClosedAndRecovers(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	previous := buildRevision
	t.Cleanup(func() { buildRevision = previous })

	buildRevision = sha
	if got := BuildID(); got != sha {
		t.Fatalf("valid injected revision = %q", got)
	}
	// A malformed *nonempty* injection must not acquire fallback authority,
	// even if this test binary happens to contain valid VCS build settings.
	for _, invalid := range []string{"unknown", "0000000000000000000000000000000000000000", sha[:39], sha + "-dirty", "0123456789ABCDEF0123456789ABCDEF01234567"} {
		buildRevision = invalid
		if got := BuildID(); got != "unknown" {
			t.Fatalf("invalid injected revision disclosed unverified identity: %q", got)
		}
	}
	buildRevision = sha
	if got := BuildID(); got != sha {
		t.Fatalf("clean reinjection failed to recover: %q", got)
	}

	buildRevision = ""
	info, ok := debug.ReadBuildInfo()
	want := "unknown"
	if ok {
		want = buildIDFromVCS(info.Settings)
	}
	if got := BuildID(); got != want {
		t.Fatalf("empty injection fallback = %q, want %q", got, want)
	}
}
