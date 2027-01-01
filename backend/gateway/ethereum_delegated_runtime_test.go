package gateway

import (
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethdelegated"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

func TestDelegatedRouteTightensWhenProofExpires(t *testing.T) {
	now := time.Unix(1776000000, 0)
	rt := &delegatedRuntime{
		now:            func() time.Time { return now },
		active:         map[string]string{"A": "A-enrollment"},
		certifiedUntil: now.Add(15 * time.Second),
		fresh: map[string]delegatedReadyRoute{"A": {
			progress: ethdelegated.ScopedDiscoveryProgress{
				EnrollmentID: "A-enrollment", Recipient: "A-recipient",
				Head: ethsource.Heads{Latest: ethsource.Header{Time: now.Unix()}},
			}, observed: now,
		}},
	}
	if v, ok := rt.route("A", "A-recipient", true); !ok || v.EnrollmentID != "A-enrollment" || !rt.anyReady() {
		t.Fatal("fresh scoped route must qualify")
	}
	if _, ok := rt.route("A", "B-recipient", true); ok {
		t.Fatal("address rotation must not fall back to the ordinary profile")
	}
	now = now.Add(15 * time.Second)
	if _, ok := rt.route("A", "A-recipient", true); ok || rt.anyReady() {
		t.Fatal("expired proof qualification must close scoped issuance")
	}
	if v, ok := rt.route("B", "B-recipient", true); !ok || v.EnrollmentID != "" {
		t.Fatal("unrelated ordinary route must stay available")
	}
}
