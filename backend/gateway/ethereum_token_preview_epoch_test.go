package gateway

import (
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/orderhttp"
)

func TestEthereumTokenBuyerPreviewGeneration(t *testing.T) {
	// Nil DB/source on purpose: the stock dispatch must use only the
	// existing bounded advisory cache and live in-process generation.
	rt := &ethRuntime{epoch: "advisory-fixture"}
	rt.setVerified(ethrail.USDC, true)
	rt.setVerified(ethrail.USDT, true)
	oldA, oldB := rt.tokenEpoch(ethrail.USDC), rt.tokenEpoch(ethrail.USDT)
	now := time.Now().UTC()
	a := orderhttp.TRONInvoice{TradeID: strings.Repeat("A", 18), ProjectID: "fixture-a", Raw: "100000",
		Method: ethrail.USDC, RecipientHex: "0x" + strings.Repeat("a", 40), CreatedAt: now, ExpiresAt: now.Add(time.Minute)}
	b := orderhttp.TRONInvoice{TradeID: strings.Repeat("B", 18), ProjectID: "fixture-b", Raw: "100000",
		Method: ethrail.USDT, RecipientHex: "0x" + strings.Repeat("b", 40), CreatedAt: now, ExpiresAt: now.Add(time.Minute)}
	keys := map[ethPreviewKey]bool{}
	for _, o := range []orderhttp.TRONInvoice{a, b} {
		keys[ethPreviewKey{o.ProjectID, o.TradeID, o.Method, o.RecipientHex, o.Raw, o.CreatedAt.UnixMilli(), o.ExpiresAt.UnixMilli()}] = true
	}
	publish := func(aEpoch, bEpoch string) {
		rt.buyerPreview.last.Store(&ethTokenPreviewSnapshot{
			ethPreviewSnapshot: ethPreviewSnapshot{now, keys},
			epochs:             map[string]string{ethrail.USDC: aEpoch, ethrail.USDT: bEpoch},
		})
	}
	d := rt.dispatch("https://pay.example.org")
	publish(oldA, oldB)
	if !d.BuyerConfirming(a) || !d.BuyerConfirming(b) {
		t.Fatal("fresh positive observations were not available")
	}

	rt.revokeTokenReadiness([]string{ethrail.USDC})
	if d.BuyerConfirming(a) || !d.BuyerConfirming(b) {
		t.Fatal("source revocation did not hide only the affected advisory")
	}

	rt.setVerified(ethrail.USDC, true)
	publish(oldA, oldB) // older in-flight read completing after requalification
	if d.BuyerConfirming(a) || !d.BuyerConfirming(b) {
		t.Fatal("revoked advisory returned after generation rotation")
	}

	publish(rt.tokenEpoch(ethrail.USDC), oldB)
	if !d.BuyerConfirming(a) || !d.BuyerConfirming(b) {
		t.Fatal("fresh observation under the new generation did not return")
	}
}
