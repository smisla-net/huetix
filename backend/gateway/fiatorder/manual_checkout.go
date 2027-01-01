package fiatorder

import (
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
)

const ManualCheckoutSchemaV3 = "huetix-bsc-usdt-checkout-v3"

// ProjectManualCheckoutV3 projects independently decoded, validated common
// MANUAL saved terms. It does not reprice, consult settings/providers, or
// revisit issuance admission on a paid, expired or cancelled order. The
// ordinary reader must still hold the exact order identity and callback
// binding. The historical RUB and USD projections remain separate.
func ProjectManualCheckoutV3(row CheckoutRowV2, terms ManualTermsV2) (CheckoutV2, error) {
	original, pair, allocation := terms.Original, terms.Pair, terms.Allocation
	amount, amountErr := fiatamount.ParseManualAmountV2(original.Currency, original.Decimal)
	expectedPair, pairErr := ManualPairV2(original.Currency)
	if terms.Schema != ManualTermsSchemaV2 || amountErr != nil || original != manualOriginalV2(amount) ||
		pairErr != nil || pair != expectedPair || terms.Rule.Pair != pair || terms.Rule.FiatPerAsset == "" ||
		allocation.Algorithm != ManualAmountAlgorithmV2 || allocation.PayableAsset == "" || row.Method != pair.Method ||
		!checkoutTradeID.MatchString(row.TradeID) || !checkoutRecipient.MatchString(row.Recipient) ||
		row.Recipient == "0x0000000000000000000000000000000000000000" || row.Recipient == pair.TokenContract ||
		row.PayableRaw == "" || row.PayableRaw != allocation.PayableRaw {
		return CheckoutV2{}, ErrInvalidCheckoutV2
	}
	created, expires := row.CreatedAt.UTC(), row.ExpiresAt.UTC()
	if !validTime(created) || !validTime(expires) || !created.Equal(terms.IssuedAt.Truncate(time.Second)) ||
		!expires.Equal(created.Add(1200*time.Second)) {
		return CheckoutV2{}, ErrInvalidCheckoutV2
	}
	switch row.Status {
	case "waiting", "paid", "expired", "cancelled":
	default:
		return CheckoutV2{}, ErrInvalidCheckoutV2
	}
	return CheckoutV2{
		Schema: ManualCheckoutSchemaV3, TradeID: row.TradeID, Status: row.Status,
		Method: pair.Method, ChainID: pair.ChainID, TokenContract: pair.TokenContract, Asset: "USDT", AssetDecimals: pair.Decimals,
		Fiat: original.Currency, Money: original.Decimal, Minor: original.Minor, Scale: original.Scale,
		Rate: terms.Rule.FiatPerAsset, RateUnit: string(original.Currency) + "/USDT", Recipient: row.Recipient,
		ActualAmount: allocation.PayableAsset, PayableRaw: allocation.PayableRaw, CreatedAt: created, ExpiresAt: expires,
	}, nil
}
