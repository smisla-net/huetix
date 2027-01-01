package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfiguredNetworksIgnoreProviderFilesAndLoadOnlyProtectedKey(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, content string, mode os.FileMode) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0400); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	bsc := write("bsc-rpc", "https://bsc.invalid/sensitive-fixture", 0400)
	write("ton.json", `{"endpoint":"https://ton.invalid/api/v3","api_key":"synthetic"}`, 0400)
	if err := os.Symlink(bsc, filepath.Join(dir, "tron-key")); err != nil {
		t.Fatal(err)
	}
	write("eth-rpc", "http://127.0.0.1/sensitive-fixture", 0400)
	key := write("bsc-key", strings.Repeat("k", 32), 0400)
	write("usdc-rpc", "https://usdc.invalid/sensitive-fixture", 0400)
	write("usdc-receivers.json", strings.Repeat("x", 8193), 0400)
	write("bnb-rpc", "https://bnb.invalid/sensitive-fixture", 0400)
	write("bnb-pilot.json", "{}", 0444)
	var notices []string
	report := func(message string) { notices = append(notices, message) }
	uid := uint32(os.Geteuid())
	s := loadConfiguredNetworkSources(dir, uid, report)
	if s.bscKey != key || len(notices) > 0 {
		t.Fatal("unexpected network key selection")
	}
	if got := loadConfiguredNetworkSources(dir, uid+1, report); got != (configuredNetworkSources{}) {
		t.Fatal("files of another owner were admitted")
	}
}
