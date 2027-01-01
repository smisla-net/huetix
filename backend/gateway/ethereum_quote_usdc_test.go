package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethrail"
)

func TestEthereumUSDCKrakenExactWireAndFreshness(t *testing.T) {
	now := time.Unix(1780000060, 0)
	metadata := `{"error":[],"result":{"USDC/USD":{"altname":"USDCUSD","wsname":"USDC/USD","base":"USDC","quote":"USD","status":"online"}}}`
	trade := func(pair, at string) string {
		return fmt.Sprintf(`{"error":[],"result":{%q:[["1.000031","3.333333",%s,"b","l","",794111]],"last":"9879999999999999999"}}`, pair, at)
	}
	if _, e := verifyKrakenEthereumUSDC([]byte(metadata), now); e != nil {
		t.Fatal(e)
	}
	for _, bad := range []string{strings.Replace(metadata, `"base":"USDC"`, `"base":"USDT"`, 1), strings.Replace(metadata, `"quote":"USD"`, `"quote":"USDT"`, 1), strings.Replace(metadata, "\"online\"", "\"cancel_only\"", 1), strings.Replace(metadata, `"online"`, `"online","status":"online"`, 1)} {
		if _, e := verifyKrakenEthereumUSDC([]byte(bad), now); e == nil {
			t.Fatal("accepted unsafe exact-USDC metadata", bad)
		}
	}
	v, e := parseKrakenEthereumUSDC([]byte(trade("USDC/USD", "1780000000.001")), now)
	if e != nil || v.ObservedAt.UnixNano() != 1780000000001000000 || v.RateUSDPerUSDT != "1.000031" || v.SourceVersion != ethrail.USDCQuote {
		t.Fatal(v, e)
	}
	for _, bad := range []string{trade("USDT/USD", "1780000000.001"), trade("USDC/USD", "1779999999.999999999"), trade("USDC/USD", "1780000065.000000001"), trade("USDC/USD", "1780000000.0000000001"), strings.Replace(trade("USDC/USD", "1780000000.001"), "\"1.000031\"", "1.000031", 1)} {
		if _, e := parseKrakenEthereumUSDC([]byte(bad), now); e == nil {
			t.Fatal("accepted unsafe USDC trade", bad)
		}
	}
	var calls []string
	tr := bscQuoteRoundTripper(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.String())
		body := metadata
		if r.URL.String() == krakenEthereumTrades {
			body = trade("USDC/USD", "1780000000.001")
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
	})
	q, e := fetchEthereumUSDCQuote(context.Background(), tr, func() time.Time { return now })
	if e != nil || q.RateUSDPerAsset != "1.000031" || len(calls) != 2 || calls[0] != krakenEthereumMetadata || calls[1] != krakenEthereumTrades {
		t.Fatal(q, calls, e)
	}
}
