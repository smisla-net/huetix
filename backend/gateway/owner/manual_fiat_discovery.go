package owner

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
)

const manualFiatOwnerDiscoveryPath = "/api/auth/manual-fiat-discovery"

type manualFiatOwnerDenomination struct {
	Fiat       fiatamount.Currency `json:"fiat"`
	MinorUnits uint8               `json:"minor_units"`
}

type manualFiatOwnerCreationDiscovery struct {
	Route     string `json:"route"`
	Readiness string `json:"readiness"`
}

type manualFiatOwnerDiscovery struct {
	Schema               string                           `json:"schema"`
	TradeType            string                           `json:"trade_type"`
	Denominations        []manualFiatOwnerDenomination    `json:"denominations"`
	OwnerInvoiceCreation manualFiatOwnerCreationDiscovery `json:"owner_invoice_creation"`
}

// MountManualFiatOwnerDiscovery reports compiled denominations, not a
// project's rates or runtime readiness. The exact, separately admitted
// policy reader is only the startup opt-in. A handler mounted on this
// process does not attest its writable SQL capability or an individual
// project's prerequisites when the request is served.
func (s *Service) MountManualFiatOwnerDiscovery(r gin.IRouter, read *ManualFiatOwnerPolicyReadAdmission, ownerCreateMounted bool) error {
	if s == nil || s.db == nil || !s.config.EnablePayments || r == nil || read == nil ||
		read.db != s.db || read.checkoutOrigin != s.config.CheckoutOrigin || read.attest == nil {
		return errManualFiatOwnerPolicyUnavailable
	}
	denoms := fiatamount.ManualDenominationsV2()
	items := make([]manualFiatOwnerDenomination, 0, len(denoms))
	for _, d := range denoms {
		items = append(items, manualFiatOwnerDenomination{Fiat: d.Currency, MinorUnits: d.MinorUnits})
	}
	createRoute := "not_mounted"
	if ownerCreateMounted {
		createRoute = "mounted"
	}
	data := manualFiatOwnerDiscovery{
		Schema: "huetix-manual-fiat-discovery-v1", TradeType: fiatamount.BSCUSDTMethod,
		Denominations:        items,
		OwnerInvoiceCreation: manualFiatOwnerCreationDiscovery{Route: createRoute, Readiness: "not_assessed"},
	}
	r.GET(manualFiatOwnerDiscoveryPath, noStore, s.RequireOwner, noQuery, func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		r := c.Request
		if r.URL == nil || r.URL.EscapedPath() != manualFiatOwnerDiscoveryPath || r.URL.ForceQuery ||
			r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			invalid(c)
			return
		}
		// No SQL/provider calls, including after auth. These are immutable
		// compilation facts and the actual mount result on this process.
		success(c, http.StatusOK, data)
	})
	s.mountManualFiatSavedQuotePreview(r, read)
	return nil
}
