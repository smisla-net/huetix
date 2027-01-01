package orderhttp

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/btcsuite/btcd/btcutil/base58"
	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

// TRONDispatch is the PG boundary. Reads return persisted terms only, without
// RPC or fresh prices, even when issuance has been switched off.
type TRONDispatch struct {
	// Optional Ethereum advisory; never used for settlement.
	BuyerConfirming func(TRONInvoice) bool
	// Only stock TRON reports whether an exact live preview matched when read began
	// and whether the current watch verified it. Neither flag means Paid.
	CheckTRONBuyerHint func(context.Context, TRONInvoice) (matched, verified bool)
	// Only the Ethereum peer supplies immutable native gas advice to buyers.
	GetBuyerByTrade func(context.Context, string) (TRONInvoice, bool, error)
	// The stock Ethereum peer may also read its saved watch state and exact finalized delegated proof.
	GetBuyerProgressByTrade func(context.Context, string) (TRONInvoice, orderstore.EthereumBuyerProgress, error)
	// Set only on the stocked TRON schema dispatch, not its Ethereum peer.
	ReadInvoiceDiagnostics func(context.Context, string, string) (orderstore.InvoiceDiagnostics, error)
	CreateAuthorized       func(context.Context, string, string, orderstore.Intent, func(context.Context, *sql.Tx, string) error) (TRONInvoice, bool, error)
	Get                    func(context.Context, string, string) (TRONInvoice, error)
	GetByTrade             func(context.Context, string) (TRONInvoice, error)
	GetByProjectTrade      func(context.Context, string, string) (TRONInvoice, error)
	ListProject            func(context.Context, string, int, *orderstore.HistoryCursor) ([]TRONInvoice, bool, error)
}

type TRONInvoice struct {
	ProjectID, ExternalOrderID, TradeID, Method, Network, TokenContract, Recipient, RecipientHex string
	PriceUSD, Rate, Base, Adjustment, Amount, Raw, Policy, QuoteSource, Status, PaymentURL, TxID string
	CreatedAt, ExpiresAt, QuoteAt                                                                time.Time
}

const tronUSDT = "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"
const tronPolicy = "tron-asset-cent-allocation-v1"
const tronContract = "tron-amount-v1"

var tronDecimal = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.[0-9]+)?$`)
var tronTxID = regexp.MustCompile(`^[0-9a-f]{64}$`)
var tronQuoteID = regexp.MustCompile(`^[a-zA-Z0-9._:-]{1,128}$`)

func isTRON(method string) bool { return method == "usdt.trc20" || method == "tron.trx" }
func tronMoney(s string) (*big.Rat, bool) {
	if len(s) > 100 || !tronDecimal.MatchString(s) {
		return nil, false
	}
	return new(big.Rat).SetString(s)
}

func validTRON(o TRONInvoice) bool {
	if !projectPattern.MatchString(o.ProjectID) || !validReference(o.ExternalOrderID) || !validTradeID(o.TradeID) || !isTRON(o.Method) || o.Network != "tron-mainnet" || o.Policy != tronPolicy ||
		(o.Method == "usdt.trc20" && o.TokenContract != tronUSDT) || (o.Method == "tron.trx" && o.TokenContract != "") ||
		!tronQuoteID.MatchString(o.QuoteSource) || o.QuoteAt.IsZero() || o.CreatedAt.UnixMilli() <= 0 || o.CreatedAt.Nanosecond()%1000000 != 0 || o.ExpiresAt.Nanosecond()%1000000 != 0 || !o.ExpiresAt.After(o.CreatedAt) ||
		orderStatus(o.Status) == 0 || (o.Status == "paid" && !tronTxID.MatchString(o.TxID)) || (o.Status != "paid" && o.TxID != "") {
		return false
	}
	if len(o.Recipient) != 34 || o.Recipient == tronUSDT {
		return false
	}
	b, v, err := base58.CheckDecode(o.Recipient)
	if err != nil || len(b) != 20 || v != 0x41 || base58.CheckEncode(b, v) != o.Recipient || o.RecipientHex != "41"+hex.EncodeToString(b) || o.RecipientHex == "41"+strings.Repeat("0", 40) {
		return false
	}
	usd, ok := tronMoney(o.PriceUSD)
	if !ok || usd.Sign() <= 0 {
		return false
	}
	rate, ok := tronMoney(o.Rate)
	if !ok || rate.Sign() <= 0 {
		return false
	}
	base, ok := tronMoney(o.Base)
	if !ok {
		return false
	}
	adj, ok := tronMoney(o.Adjustment)
	if !ok {
		return false
	}
	amount, ok := tronMoney(o.Amount)
	if !ok {
		return false
	}
	hundred := big.NewRat(100, 1)
	cents := new(big.Rat).Mul(new(big.Rat).Quo(usd, rate), hundred)
	cents.Add(cents, big.NewRat(1, 2))
	k := new(big.Int).Quo(cents.Num(), cents.Denom())
	if k.Sign() == 0 {
		k.SetInt64(1)
	}
	adjCents := new(big.Rat).Mul(adj, hundred)
	raw := new(big.Rat).Mul(amount, big.NewRat(1000000, 1))
	return base.Cmp(new(big.Rat).SetFrac(k, big.NewInt(100))) == 0 && adj.Sign() >= 0 && adj.Cmp(big.NewRat(1, 1)) <= 0 && adjCents.IsInt() &&
		amount.Cmp(new(big.Rat).Add(base, adj)) == 0 && raw.IsInt() && o.Raw == raw.Num().String()
}

func (h *Handler) tronValid(o TRONInvoice) bool {
	return (validTRON(o) || validEthereum(o)) && o.PaymentURL == h.config.CheckoutOrigin+checkoutPrefix+o.TradeID
}

func tronWire(o TRONInvoice) gin.H {
	if isEthereum(o.Method) {
		return ethereumWire(o)
	}
	asset := "USDT"
	var token any = tronUSDT
	if o.Method == "tron.trx" {
		asset = "TRX"
		token = nil
	}
	return gin.H{"trade_id": o.TradeID, "trade_type": o.Method, "network": o.Network, "chain_id": nil, "tron_chain_id": "0x2b6653dc", "token_contract": token, "decimals": 6,
		"crypto": asset, "fiat": "USD", "money": o.PriceUSD, "rate": o.Rate, "rate_unit": "USD/" + asset, "quote_source": o.QuoteSource, "quote_observed_at": o.QuoteAt.UTC().Format(time.RFC3339Nano),
		"base_amount": o.Base, "adjustment_amount": o.Adjustment, "amount": o.Amount, "amount_raw": o.Raw, "address": o.Recipient, "address_raw": o.RecipientHex,
		"amount_policy": o.Policy, "payment_contract": tronContract, "memo_required": false, "memo": nil, "status": orderStatus(o.Status), "mode": "fixed", "reselect": false,
		"created_at": o.CreatedAt.Unix(), "expired_at": o.ExpiresAt.Unix(), "created_at_ms": o.CreatedAt.UnixMilli(), "expires_at_ms": o.ExpiresAt.UnixMilli(),
		"created_at_utc": o.CreatedAt.UTC().Format(time.RFC3339Nano), "expired_at_utc": o.ExpiresAt.UTC().Format(time.RFC3339Nano)}
}

func tronMerchant(o TRONInvoice) gin.H {
	v := tronWire(o)
	v["external_order_id"] = o.ExternalOrderID
	v["payment_url"] = o.PaymentURL
	return v
}
func tronBuyer(o TRONInvoice) gin.H {
	v := tronWire(o)
	v["token"] = o.Recipient
	v["actual_amount"] = o.Amount
	v["actual_amount_raw"] = o.Raw
	return v
}

// Auth has completed before validating this method-specific opt-in, and PG
// must reauthorize inside its final transaction (also for idempotent retries).
func (h *Handler) tronCreate(c *gin.Context, r *http.Request, project, token, method string, intent orderstore.Intent) {
	merchant := token != ""
	fail := func(status int, s string) {
		if merchant {
			merchantError(c, status, s)
		} else {
			ownerError(c, status, s)
		}
	}
	d := h.config.TRON
	if isEthereum(method) {
		d = h.config.Ethereum
	}
	if d == nil || d.CreateAuthorized == nil {
		fail(503, "payment_not_ready")
		return
	}
	o, created, err := d.CreateAuthorized(r.Context(), project, method, intent, func(ctx context.Context, tx *sql.Tx, p string) error {
		if p != project {
			return owner.ErrUnauthorized
		}
		if merchant {
			return h.config.AuthorizeMerchantCreate(ctx, tx, token, p)
		}
		return h.config.AuthorizeOwnerCreate(ctx, tx, r, p)
	})
	if err != nil {
		s, code := createError(err)
		if !merchant {
			switch {
			case errors.Is(err, owner.ErrUnauthorized):
				s, code = 403, "auth.session_expired"
			case errors.Is(err, owner.ErrNotFound):
				s, code = 404, "payment_not_available"
			case code == "order_create_unavailable":
				code = "payment_unconfirmed"
			}
		}
		fail(s, code)
		return
	}
	usd, ok := tronMoney(o.PriceUSD)
	requested, rok := tronMoney(intent.PriceUSD)
	if !ok || !rok || usd.Cmp(requested) != 0 || o.ProjectID != project || o.Method != method || o.ExternalOrderID != intent.ExternalOrderID || !h.tronValid(o) {
		fail(503, "order_create_unavailable")
		return
	}
	status := successStatus(created)
	data := tronMerchant(o)
	if merchant {
		p, err := h.config.MerchantProject(r.Context(), token)
		if err != nil || p != project {
			fail(503, "order_create_unavailable")
			return
		}
		data["received_amount"] = nil
		c.JSON(status, gin.H{"code": status, "msg": "success", "data": data})
	} else {
		if !h.authorizeOwner(c, r, project, "payment_not_available") {
			return
		}
		data["checkout_url"] = o.PaymentURL
		c.JSON(status, gin.H{"code": status, "data": data})
	}
}

func (h *Handler) tronRead(ctx context.Context, project, key string, byTrade bool) (TRONInvoice, int, bool) {
	return h.tronReadWithBuyerProfile(ctx, project, key, byTrade, nil)
}

type buyerNativeTerms struct {
	profile                  string
	networkConfirmed         bool
	ethereumPreviewWatchHeld sql.NullBool
}

func (h *Handler) tronReadWithBuyerProfile(ctx context.Context, project, key string, byTrade bool, buyerNative *buyerNativeTerms) (TRONInvoice, int, bool) {
	for _, d := range []*TRONDispatch{h.config.TRON, h.config.Ethereum} {
		if d == nil {
			continue
		}
		o, status, handled := h.readFixedDispatch(ctx, d, project, key, byTrade, buyerNative)
		if handled {
			if status == 200 && ((d == h.config.Ethereum) != isEthereum(o.Method)) {
				return TRONInvoice{}, 503, true
			}
			return o, status, true
		}
	}
	return TRONInvoice{}, 0, false
}
func (h *Handler) readFixedDispatch(ctx context.Context, d *TRONDispatch, project, key string, byTrade bool, buyerNative *buyerNativeTerms) (TRONInvoice, int, bool) {
	if d == nil || (byTrade && !validTradeID(key)) {
		return TRONInvoice{}, 0, false
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var o TRONInvoice
	var buyer orderstore.EthereumBuyerProgress
	var savedNativeProfileRead bool
	var err error
	switch {
	case byTrade && project != "" && d.GetByProjectTrade != nil:
		o, err = d.GetByProjectTrade(ctx, project, key)
	case byTrade && project == "" && buyerNative != nil && d == h.config.Ethereum && d.GetBuyerProgressByTrade != nil:
		o, buyer, err = d.GetBuyerProgressByTrade(ctx, key)
		savedNativeProfileRead = true
	case byTrade && project == "" && buyerNative != nil && d == h.config.Ethereum && d.GetBuyerByTrade != nil:
		o, buyer.Delegated, err = d.GetBuyerByTrade(ctx, key)
		savedNativeProfileRead = true
	case byTrade && project == "" && d.GetByTrade != nil:
		o, err = d.GetByTrade(ctx, key)
	case !byTrade && project != "" && d.Get != nil:
		o, err = d.Get(ctx, project, key)
	default:
		return TRONInvoice{}, 503, true
	}
	if errors.Is(err, orderstore.ErrMissing) {
		return TRONInvoice{}, 0, false
	}
	if err != nil || !h.tronValid(o) || (project != "" && o.ProjectID != project) || (byTrade && o.TradeID != key) || (!byTrade && o.ExternalOrderID != key) {
		return TRONInvoice{}, 503, true
	}
	if (buyer.Delegated && o.Method != "ethereum.eth") || (buyer.NetworkConfirmed && !buyer.Delegated) {
		return TRONInvoice{}, 503, true
	}
	if savedNativeProfileRead && buyerNative != nil && d == h.config.Ethereum {
		buyerNative.ethereumPreviewWatchHeld = buyer.PreviewWatchHeld
	}
	if savedNativeProfileRead && buyerNative != nil && o.Method == "ethereum.eth" {
		buyerNative.profile = "plain-direct-v1"
		if buyer.Delegated {
			buyerNative.profile = "eip7702-direct-v1"
			buyerNative.networkConfirmed = buyer.NetworkConfirmed
		}
	}
	return o, 200, true
}

func (h *Handler) tronReadOwner(c *gin.Context, r *http.Request, p, key string, byTrade bool) bool {
	o, s, handled := h.tronRead(r.Context(), p, key, byTrade)
	if !handled {
		return false
	}
	if s != 200 {
		ownerError(c, s, "order_history_unavailable")
		return true
	}
	data := h.tronHistoryRow(r.Context(), o)
	if byTrade {
		data["expires_at"] = o.ExpiresAt
		data["tx_hash"] = nil
		if o.Status == "paid" {
			data["tx_hash"] = o.TxID
		}
	}
	if !h.authorizeOwner(c, r, p, "order_not_found") {
		return true
	}
	c.JSON(200, gin.H{"code": 200, "data": data})
	return true
}

func (h *Handler) tronHistoryRow(ctx context.Context, o TRONInvoice) gin.H {
	data := tronMerchant(o)
	data["project_id"] = o.ProjectID
	data["created_at"] = o.CreatedAt.UTC()
	data["checkout_url"] = o.PaymentURL
	data["payment_state"] = o.Status
	data["delivery_state"] = "not_started"
	if o.Status == "paid" {
		data["delivery_state"] = h.deliveryState(ctx, o.ProjectID, o.TradeID)
	}
	return data
}
