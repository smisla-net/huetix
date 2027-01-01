// This opt-in public-source timing probe is offline by default. It is not a
// checkout provider: it never reads an invoice, DB, deployment or key. A sample
// returning before finality is necessary, not sufficient, for a useful preview.
package bnbsource

import (
	"context"
	"encoding/json"
	"fmt"

	"os"
	"testing"
	"time"
)

func TestNativePreviewBoundedNeutralMainnet(t *testing.T) {
	if os.Getenv("HUETIX_PROBE_BNB_PREFINAL") != "1" {
		t.Skip("offline by default")
	}
	c, err := NewClient("https://bnb-mainnet.g.alchemy.com/public")
	if err != nil {
		t.Fatal(err)
	}
	httpRPC := c.rpc.(*httpRPC)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	picked := false
	r, err := sampleNativePreview(ctx, httpRPC, time.Now, func(Event) bool {
		if picked {
			return false
		}
		picked = true
		return true
	})
	t.Logf("single neutral sample: %+v wire_bytes=%d elapsed=%s", r, r.bytes, time.Since(start).Round(time.Millisecond))
	if err != nil {
		t.Fatalf("inconclusive probe: %v", err)
	}
}

// No surface exposes the probe's unrestricted neutral recipient matching.
// Demonstrate exactly one full block, and suppression after finality/reorg.
func TestNativePreviewProbeBoundaries(t *testing.T) {
	f := Header{100, header101.Timestamp - 1, digest(100), digest(99)}
	row := grossRow(2)
	for _, tc := range []struct {
		name string
		end  Header
		want bool
		bad  bool
	}{
		{"prefinal", f, true, false}, {"already final", header101, false, false},
		{"contradicting final", Header{f.Height, f.Timestamp, digest(90), f.ParentHash}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock := newFixture(t, f, row)
			mock.set(headerMap(header101, []map[string]any{row}), "eth_getBlockByNumber", "latest", true)
			mock.set(headerMap(header101, []string{}), "eth_getBlockByNumber", numberedTag(header101.Height), false)
			mock.set(grossReceipt(row), "eth_getTransactionReceipt", row["hash"])
			rpc := &sampleFinalRPC{RPC: mock, final: tc.end}
			got, err := sampleNativePreview(context.Background(), rpc, func() time.Time { return time.Unix(int64(header101.Timestamp), 0) }, func(Event) bool { return true })
			if (err != nil) != tc.bad || got.eligible != tc.want || got.full != 1 || got.calls != 8 {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
}

type sampleFinalRPC struct {
	RPC
	final Header
	n     int
}

func (s *sampleFinalRPC) Call(ctx context.Context, m string, p []any) (json.RawMessage, error) {
	if m == "eth_getBlockByNumber" && len(p) == 2 && p[0] == "finalized" {
		s.n++
		if s.n == 2 {
			return asJSON(headerMap(s.final, []string{})), nil
		}
	}
	if s.n > 2 {
		return nil, fmt.Errorf("unbounded final reread")
	}
	return s.RPC.Call(ctx, m, p)
}

func TestNativePreviewMismatchedAmountCostsOneRPC(t *testing.T) {
	row := grossRow(2)
	f := newFixture(t, header102, row)
	f.set(headerMap(header101, []map[string]any{row}), "eth_getBlockByNumber", "latest", true)
	c, err := NewGrossDirectVerifier(f, watchedA)
	if err != nil {
		t.Fatal(err)
	}
	hit, err := c.Preview(context.Background(), map[string]bool{"1": true})
	if err != nil || hit.RawAmount != "" || len(f.recorded()) != 1 {
		t.Fatalf("no-match must cost one latest full request: %+v %v %v", hit, err, f.recorded())
	}
}
