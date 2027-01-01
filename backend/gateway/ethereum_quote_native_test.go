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

func TestEthereumNativeKrakenQuote(t *testing.T) {
	now := time.Unix(1780000060, 0)
	meta := `{"error":[],"result":{"ETH/USD":{"altname":"ETHUSD","wsname":"ETH/USD","base":"ETH","quote":"USD","status":"online"}}}`
	trade := `{"error":[],"result":{"ETH/USD":[["3537.031","0.03105213",1780000000.000000001,"b","l","",794111]],"last":"9879999999999999999"}}`
	for name, x := range map[string]struct {
		meta, trade string
		pass        bool
	}{
		"positive":                           {meta, trade, true},
		"other market":                       {strings.Replace(meta, "\"ETH\"", "\"USDC\"", 1), trade, false},
		"wrong result pair":                  {meta, strings.Replace(trade, "ETH/USD", "USDC/USD", 1), false},
		"stale transaction not fresh cursor": {meta, strings.Replace(trade, "1780000000.000000001", "1779999999.999999999", 1), false},
		"wrong unit":                         {strings.Replace(meta, "\"USD\"", "\"USDT\"", 1), trade, false},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			tr := bscQuoteRoundTripper(func(r *http.Request) (*http.Response, error) {
				calls++
				body := x.meta
				expect := "https://api.kraken.com/0/public/AssetPairs?pair=ETHUSD&assetVersion=1"
				if calls == 2 {
					expect = "https://api.kraken.com/0/public/Trades?pair=ETHUSD&count=1&assetVersion=1"
					body = x.trade
				}
				if r.Method != "GET" || r.URL.String() != expect {
					return nil, fmt.Errorf("unexpected ETH price market")
				}
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
			})
			q, e := fetchEthereumNativeQuote(context.Background(), tr, func() time.Time { return now })
			if x.pass {
				if e != nil || calls != 2 || q.RateUSDPerAsset != "3537.031" || q.SourceVersion != ethrail.NativeQuote || q.ObservedAt.UnixNano() != 1780000000000000001 {
					t.Fatal(q, calls, e)
				}
			} else if e == nil {
				t.Fatal("accepted different, non-USD or stale market", q)
			}
		})
	}
}
