package gateway

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestBSCProjectWindowStartup(t *testing.T) {
	now := time.Now()
	start := now.Add(time.Minute).Unix()
	scope := fmt.Sprintf(`"run":"1234567890abcdef1234567890abcdef","A":"prj_%s","B":"prj_%s"`, strings.Repeat("a", 32), strings.Repeat("b", 32))
	config := func(at int64) string { return fmt.Sprintf(`{"start":%d,%s}`, at, scope) }
	off, err := ParseBSCProjectWindow("", now)
	if err != nil || off != nil {
		t.Fatal("empty config enabled observation")
	}
	window, err := ParseBSCProjectWindow(config(start), now)
	if err != nil || window == nil || window.close.Sub(window.start) != 120*time.Second {
		t.Fatal("valid observation window was refused")
	}
	for _, raw := range []string{config(now.Unix()), config(now.Add(11 * time.Minute).Unix()),
		fmt.Sprintf(`{"start":%d,"A":"not-a-project","B":"not-a-project"}`, start)} {
		if invalid, err := ParseBSCProjectWindow(raw, now); err == nil || invalid != nil {
			t.Fatal("invalid observation scope accepted")
		}
	}
}

func TestBSCProjectWindowEmitsAtMostTwoBoundaries(t *testing.T) {
	var output bytes.Buffer
	// An unavailable source has no guard to call, and must yield null.
	// Short test boundaries exercise real timers, then the same startup
	// times are deliberately reused to model an attempted process restart.
	observer := bscProjectWindowObserver{}
	now := time.Now().Add(80 * time.Millisecond)
	window := &BSCProjectWindow{start: now, close: now.Add(80 * time.Millisecond), run: "1234567890abcdef1234567890abcdef"}
	revision := strings.Repeat("a", 40)
	observer.run(t.Context(), nil, revision, &output)
	observer.run(t.Context(), window, revision, &output)
	observer.run(t.Context(), window, revision, &output)
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d observations from one window including a restart", len(lines))
	}
	for _, line := range lines {
		if !strings.HasPrefix(line, bscProjectWindowLog+" ") || !strings.HasSuffix(line, `"ready":{"A":null,"B":null},"match":{"A":null,"B":null}}`) {
			t.Fatal("unavailable source did not produce a redacted unknown pair")
		}
	}
}
