package orderhttp

import (
	"context"
	"database/sql"

	"github.com/smisla-net/huetix/backend/gateway/networksettings"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

func (h *Handler) payLinkMethod(method string) bool {
	if rail := h.utxoMethod(method); rail != nil {
		return rail.Automatic()
	}
	switch method {
	case "usdt.bep20":
		return true
	case "usdc.bep20":
		return h.config.USDC != nil
	case "bsc.bnb":
		return h.config.BNB != nil
	case "ton.gram", "usdt.ton":
		store, ok := h.config.Store.(*orderstore.Store)
		return ok && store.TONCatalog && (method == "usdt.ton" || h.config.BuyerUIGRAM)
	case "usdt.trc20", "tron.trx":
		return h.config.TRON != nil && h.config.TRON.CreateAuthorized != nil
	case "usdt.erc20", "usdc.erc20", "ethereum.eth":
		return h.config.Ethereum != nil && h.config.Ethereum.CreateAuthorized != nil
	default:
		return false
	}
}

// AvailablePayLinkMethods filters a set of proposed public choices. The
// saved offer always retains its original methods, pricing reference and
// selected invoice. This filter never participates in authorization or replay.
func (h *Handler) AvailablePayLinkMethods(ctx context.Context, methods []string) ([]string, error) {
	available := make([]string, 0, len(methods))
	policy := map[string]networksettings.Issuance{}
	store, stock := h.config.Store.(*orderstore.Store)
	for _, method := range methods {
		if !h.payLinkMethod(method) {
			continue
		}
		if !h.config.ManagedLinkIssuance {
			available = append(available, method)
			continue
		}
		if rail := h.utxoMethod(method); rail != nil {
			allowed, err := rail.OfferIssuanceEnabled(ctx)
			if err != nil {
				return nil, err
			}
			if allowed {
				available = append(available, method)
			}
			continue
		}
		network := networksettings.IssuanceNetwork(method)
		if !stock || store.DB == nil || network == "" {
			return nil, orderstore.ErrUnavailable
		}
		flags, loaded := policy[network]
		if !loaded {
			var err error
			flags, err = networksettings.ReadIssuance(ctx, store.DB, network)
			if err != nil {
				return nil, err
			}
			policy[network] = flags
		}
		if flags.Enabled[method] {
			available = append(available, method)
		}
	}
	return available, nil
}

func (h *Handler) issuePayLink(ctx context.Context, project, method string, intent orderstore.Intent,
	authorize func(context.Context, *sql.Tx, string) error) (string, error) {
	matches := func(scoped, ref, usd, rail string) bool {
		return scoped == project && ref == intent.ExternalOrderID && rail == method &&
			validUSD(usd) && payLinkUSD(usd) == intent.PriceUSD
	}
	current := func(trade, url string) bool {
		return validTradeID(trade) && url == h.config.CheckoutOrigin+checkoutPrefix+trade
	}
	if rail := h.utxoMethod(method); rail != nil {
		o, _, err := rail.Create(ctx, project, intent, authorize)
		if err != nil {
			return "", err
		}
		if matches(o.Project, o.External, o.USD, o.Method) {
			return o.Trade, nil
		}
		return "", orderstore.ErrUnavailable
	}
	switch method {
	case "usdc.bep20":
		o, _, err := h.config.USDC.issuer().CreateAuthorized(ctx, project, intent, authorize)
		if err != nil {
			return "", err
		}
		if _, ok := h.usdcOwnerCreate(project, intent.ExternalOrderID, o); ok &&
			matches(o.ProjectID, o.ExternalID, o.PriceUSD, o.Method) && current(o.TradeID, o.PaymentURL) {
			return o.TradeID, nil
		}
	case "bsc.bnb":
		o, _, err := h.config.BNB.issuer(project).CreateAuthorized(ctx, project, intent, authorize)
		if err != nil {
			return "", err
		}
		if validBNBInvoice(o) && matches(o.ProjectID, o.ExternalOrderID, o.Terms.PriceUSD, o.Method) &&
			current(o.TradeID, o.PaymentURL) && (o.Status != "paid" || !h.bnbPaidUnavailable(ctx, o)) {
			return o.TradeID, nil
		}
	case "usdt.trc20", "tron.trx", "usdt.erc20", "usdc.erc20", "ethereum.eth":
		d := h.config.TRON
		if isEthereum(method) {
			d = h.config.Ethereum
		}
		o, _, err := d.CreateAuthorized(ctx, project, method, intent, authorize)
		if err != nil {
			return "", err
		}
		if h.tronValid(o) && matches(o.ProjectID, o.ExternalOrderID, o.PriceUSD, o.Method) && current(o.TradeID, o.PaymentURL) {
			return o.TradeID, nil
		}
	case "usdt.bep20", "usdt.ton", "ton.gram":
		o, _, err := h.createForMethod(ctx, method, project, intent, func(ctx context.Context, tx *sql.Tx, scope string) error {
			if err := authorize(ctx, tx, scope); err != nil {
				return err
			}
			if h.usesLockedTONIssuer(method) {
				return nil // stock TON already checks cross-rail identity under its project lock
			}
			return h.guardRuntimeCreate(ctx, tx, scope, intent.ExternalOrderID, method)
		})
		if err != nil {
			return "", err
		}
		savedMethod := "usdt.bep20"
		if o.TON != nil {
			savedMethod = o.TON.Rail()
		}
		if matches(o.ProjectID, o.ExternalOrderID, o.PriceUSD, savedMethod) && current(o.TradeID, o.PaymentURL) {
			return o.TradeID, nil
		}
	}
	return "", orderstore.ErrUnavailable
}
