package orderhttp

import (
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

func TestCommonManualFiatMerchantMountRejectsUnattestedIssuer(t *testing.T) {
	router := gin.New()
	h := &Handler{}
	for _, issuer := range []*orderstore.ManualFiatIssuerV2{nil, {}} {
		if err := h.MountCommonManualFiatMerchantCreate(router, issuer); err != orderstore.ErrUnavailable {
			t.Fatal("unattested common writer reached the route")
		}
	}
	if len(router.Routes()) != 0 {
		t.Fatal("denied writer left a routable endpoint")
	}
}

func TestCommonManualFiatCreateReadbackBindsTenantScaleAndProtocol(t *testing.T) {
	h := &Handler{config: Config{CheckoutOrigin: manualRUBTestOrigin}}
	for _, example := range []struct {
		currency, input, decimal, minor string
		scale                           uint8
	}{
		{"JPY", "1999", "1999", "1999", 0},
		{"UAH", "10.4", "10.40", "1040", 2},
		{"KWD", "3.234", "3.234", "3234", 3},
	} {
		t.Run(example.currency, func(t *testing.T) {
			in, err := orderstore.ParseManualFiatIntentV2(manualRUBTestRef, fiatamount.BSCUSDTMethod, example.currency, example.input)
			if err != nil {
				t.Fatal(err)
			}
			prior := manualRUBTestSaved()
			prior.CallbackProfile = orderstore.FixedFiatCallbackProfileV3
			prior.Checkout.Schema = fiatorder.ManualCheckoutSchemaV3
			prior.Checkout.Fiat, prior.Checkout.Money, prior.Checkout.Minor, prior.Checkout.Scale =
				fiatamount.Currency(example.currency), example.decimal, example.minor, example.scale
			prior.Checkout.RateUnit = example.currency + "/USDT"
			if !h.validCommonManualCreateReadback(prior, manualRUBTestProject, in, true) ||
				!h.validCommonManualCreateReadback(prior, manualRUBTestProject, in, false) {
				t.Fatal("exact expected saved order refused")
			}
			for _, corrupt := range []func(*orderstore.FixedFiatSavedRead){
				func(v *orderstore.FixedFiatSavedRead) { v.ProjectID = manualRUBTestOther },
				func(v *orderstore.FixedFiatSavedRead) { v.Checkout.Scale++ },
				func(v *orderstore.FixedFiatSavedRead) { v.Checkout.Minor = "1" },
				func(v *orderstore.FixedFiatSavedRead) { v.Checkout.RateUnit = "USD/USDT" },
				func(v *orderstore.FixedFiatSavedRead) { v.CallbackProfile = orderstore.FixedFiatCallbackProfileV2 },
				func(v *orderstore.FixedFiatSavedRead) { v.Checkout.ExpiresAt = v.Checkout.ExpiresAt.Add(time.Second) },
			} {
				bad := prior
				corrupt(&bad)
				if h.validCommonManualCreateReadback(bad, manualRUBTestProject, in, false) {
					t.Fatal("inconsistent row escaped authenticated readback")
				}
			}
		})
	}
	historical := manualRUBTestSaved()
	historical.CallbackProfile = orderstore.FixedFiatCallbackProfileV2
	rub, err := orderstore.ParseManualFiatIntentV2(manualRUBTestRef, fiatamount.BSCUSDTMethod, "RUB", historical.Checkout.Money)
	if err != nil || !h.validCommonManualCreateReadback(historical, manualRUBTestProject, rub, false) ||
		h.validCommonManualCreateReadback(historical, manualRUBTestProject, rub, true) {
		t.Fatal("historical RUB is replay-only under the common route")
	}
}
