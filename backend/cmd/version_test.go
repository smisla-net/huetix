package cmd

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestVersionBuildSHAOnlyReportsExactSource(t *testing.T) {
	const revision = "2450800000000000000000000000000000000000"
	for _, tc := range []struct {
		name, buildID string
		want          bool
	}{
		{"clean", revision, true},
		{"unknown", "unknown", false},
		{"dirty", revision + "-dirty", false},
		{"null", strings.Repeat("0", 40), false},
		{"short", revision[:39], false},
		{"uppercase", strings.Repeat("A", 40), false},
		{"nonhex", strings.Repeat("z", 40), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := writeVersionBuildSHA(&out, tc.buildID)
			if tc.want {
				if err != nil || out.String() != revision+"\n" {
					t.Fatalf("want full build SHA and success; got %q, %v", out.String(), err)
				}
				return
			}
			if out.Len() != 0 || err == nil || !strings.Contains(err.Error(), "rebuild from a clean, pinned checkout") {
				t.Fatalf("want no build SHA and repair guidance; got %q, %v", out.String(), err)
			}
		})
	}
}

func TestGatewayVersionOutput(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"version"}, "Huetix version: 0.0.1\n"},
		{[]string{"version", "--build-sha=false"}, "Huetix version: 0.0.1\n"},
		{[]string{"--version"}, "huetix version 0.0.1\n"},
	} {
		var out bytes.Buffer
		app := Gateway()
		app.Writer, app.ErrWriter = &out, io.Discard
		if err := app.Run(t.Context(), append([]string{"huetix"}, tc.args...)); err != nil || out.String() != tc.want {
			t.Errorf("%v = %q, %v; want %q", tc.args, out.String(), err, tc.want)
		}
	}
}

type versionErrorWriter struct{ err error }

func (w versionErrorWriter) Write([]byte) (int, error) {
	return 0, w.err
}

func TestVersionReportsWriteFailure(t *testing.T) {
	errWrite := errors.New("synthetic writer failure")
	output := versionErrorWriter{errWrite}
	app := Gateway()
	app.Writer, app.ErrWriter = output, io.Discard
	if err := app.Run(t.Context(), []string{"huetix", "version"}); !errors.Is(err, errWrite) {
		t.Fatalf("version error = %v, want writer failure", err)
	}
	const revision = "0123456789abcdef0123456789abcdef01234567"
	if err := writeVersionBuildSHA(output, revision); !errors.Is(err, errWrite) {
		t.Fatalf("version --build-sha error = %v, want writer failure", err)
	}
}
