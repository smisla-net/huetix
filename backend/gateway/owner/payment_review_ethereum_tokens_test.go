package owner

import (
	"strings"
	"testing"
)

func TestEthereumTokenReviewTxIDIsOneExactSelector(t *testing.T) {
	id := strings.Repeat("aB13", 16)
	if got, ok := parseEthereumTokenReviewTxID("tx_id=0x" + id); !ok || got != "0x"+strings.ToLower(id) {
		t.Fatalf("valid selector was not normalized: %q %t", got, ok)
	}
	for i, bad := range []string{
		"", "tx_id", "tx_id=", "tx_id=" + id, "tx_id=0x" + id[:63], "tx_id=0x" + id + "0",
		"txid=0x" + id, "tx_id=0X" + id, "Tx_id=0x" + id, "tx_id=0x" + id + "&", "&tx_id=0x" + id,
		"tx_id=0x" + id + "&tx_id=0x" + id, "tx_id=0x" + id + "&other=x", "tx_id=0x" + id[:63] + "G",
		"tx_id=0x" + id[:62] + "а", "tx_id=0x" + id[:61] + "%31", "tx_id=0x" + id[:63] + "\n",
		"tx_id=0x" + id[:63] + "\x00", "tx_id=0x" + id[:63] + "+",
	} {
		if got, ok := parseEthereumTokenReviewTxID(bad); ok || got != "" {
			t.Fatalf("invalid selector case %d accepted", i)
		}
	}
}
