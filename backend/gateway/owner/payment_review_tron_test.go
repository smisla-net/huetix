package owner

import (
	"strings"
	"testing"
)

func TestTRONReviewTxIDIsOneExactSelector(t *testing.T) {
	id := strings.Repeat("aB13", 16)
	if got, ok := parseTRONReviewTxID("tx_id=" + id); !ok || got != strings.ToLower(id) {
		t.Fatalf("valid selector was not normalized: %q %t", got, ok)
	}
	for i, bad := range []string{
		"", "tx_id", "tx_id=", "tx_id=" + id[:63], "tx_id=" + id + "0", "txid=" + id,
		"tx_id=0x" + id, "Tx_id=" + id, "tx_id=" + id + "&", "&tx_id=" + id, "tx_id=" + id + "&tx_id=" + id,
		"tx_id=" + id + "&other=x", "tx_id=" + id[:63] + "G", "tx_id=" + id[:62] + "а", "tx_id=" + id[:61] + "%31",
		"tx_id=" + id[:63] + "\n", "tx_id=" + id[:63] + "\x00", "tx_id=" + id[:63] + "+",
	} {
		if got, ok := parseTRONReviewTxID(bad); ok || got != "" {
			t.Fatalf("invalid selector case %d accepted", i)
		}
	}
}
