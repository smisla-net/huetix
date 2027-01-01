package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLimitedUSDTFilesOnly(t *testing.T) {
	dir := t.TempDir()
	bsc, ton := filepath.Join(dir, "bsc-rpc"), filepath.Join(dir, "ton.json")
	write := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0400); err != nil {
			t.Fatal(err)
		}
	}
	write(bsc, "https://rpc.invalid/synthetic")
	write(ton, `{"endpoint":"https://ton.invalid/api/v3","api_key":"synthetic"}`)
	var out strings.Builder
	if err := checkLimitedUSDTSources(bsc, ton, &out); err != nil || out.Len() != 0 {
		t.Fatal("mounted files refused")
	}
	out.Reset()
	bad := filepath.Join(dir, "http")
	write(bad, "http://127.0.0.1/synthetic")
	if err := checkLimitedUSDTSources(bad, ton, &out); err != errLimitedUSDT || out.String() != "HOLD_FIRST_OWNER_USDT_BSC\n" {
		t.Fatal("accepted non-HTTPS RPC")
	}
	out.Reset()
	if err := os.Chmod(ton, 0444); err != nil {
		t.Fatal(err)
	}
	if err := checkLimitedUSDTSources(bsc, ton, &out); err != errLimitedUSDT || out.String() != "HOLD_FIRST_OWNER_USDT_TON\n" {
		t.Fatal("accepted exposed file or emitted unexpected output")
	}
	if limitedUSDTConfig("HUETIX_M0_TON_USDT_ISSUANCE") != "1" || limitedUSDTConfig("HUETIX_M0_TON_SOURCE_FILE") != installedTONFile ||
		limitedUSDTConfig("HUETIX_M0_TON_NATIVE_ISSUANCE") != "" || limitedUSDTConfig("HUETIX_M0_TON_SHARED_RETRY") != "" {
		t.Fatal("unexpected TON method selection")
	}
}

func TestGatewayRPCHistoryEnv(t *testing.T) {
	t.Setenv("HUETIX_M0_BSC_RPC_URL", "https://primary.invalid/canary")
	t.Setenv("HUETIX_M0_BSC_RPC_URL_FILE", "")
	file := filepath.Join(t.TempDir(), "reserve")
	if err := os.WriteFile(file, []byte("https://reserve.invalid/canary"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HUETIX_M0_BSC_RPC_RESERVE_URL_FILE", file)
	t.Setenv("HUETIX_M0_BSC_RPC_HISTORY_MAX_AGE", "")
	t.Setenv("HUETIX_M0_BSC_RPC_RESERVE_HISTORY_MAX_AGE", "")
	if _, err := gatewayRPCFromEnv(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HUETIX_M0_BSC_RPC_HISTORY_MAX_AGE", "1h")
	t.Setenv("HUETIX_M0_BSC_RPC_RESERVE_HISTORY_MAX_AGE", "25h")
	if _, err := gatewayRPCFromEnv(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HUETIX_M0_BSC_RPC_RESERVE_HISTORY_MAX_AGE", "rejected-marker")
	if _, err := gatewayRPCFromEnv(); err == nil || !strings.Contains(err.Error(), "reserve BSC RPC") || strings.Contains(err.Error(), "rejected-marker") {
		t.Fatal("reserve policy environment was not enforced and redacted")
	}
	t.Setenv("HUETIX_M0_BSC_RPC_RESERVE_HISTORY_MAX_AGE", "")
	t.Setenv("HUETIX_M0_BSC_RPC_HISTORY_MAX_AGE", "rejected-marker")
	if _, err := gatewayRPCFromEnv(); err == nil || !strings.Contains(err.Error(), "primary BSC RPC") || strings.Contains(err.Error(), "rejected-marker") {
		t.Fatal("primary policy environment was not enforced and redacted")
	}
}
