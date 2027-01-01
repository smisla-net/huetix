package orderhttp

import (
	"bytes"
	"os/exec"
	"testing"
)

// Send the actual buyer endpoint response through the TypeScript decoder.
func checkBSCBuyerQR(t *testing.T, method, status string, body []byte) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("requires Node.js 24+ for the checkout reader")
	}
	cmd := exec.CommandContext(t.Context(), node, "../../../tests/checkout-bsc-wire.mjs", method, status)
	cmd.Stdin = bytes.NewReader(body)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("decode %s %s: %v\n%s", method, status, err, out)
	}
}
