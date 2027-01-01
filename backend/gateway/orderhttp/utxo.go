package orderhttp

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
)

// The four preconditions travel together. An explicitly empty field is
// not an unguarded request. Other methods must never ignore these fields.
func merchantReceiverExpectation(fields map[string]string) (*utxo.ExpectedReceiver, bool) {
	project, p := fields["expected_project_id"]
	network, n := fields["expected_network"]
	address, a := fields["expected_address"]
	version, v := fields["expected_callback_version"]
	if !p && !n && !a && !v {
		return nil, true
	}
	method := fields["trade_type"]
	if (method != utxo.Bitcoin && method != utxo.Litecoin) || !projectPattern.MatchString(project) || network == "" || address == "" {
		return nil, false
	}
	value, err := strconv.ParseInt(version, 10, 64)
	if err != nil || value < 1 || strconv.FormatInt(value, 10) != version {
		return nil, false
	}
	return &utxo.ExpectedReceiver{ProjectID: project, Network: network, Address: address, CallbackVersion: value}, true
}

func (h *Handler) utxoMethod(method string) *utxo.Rail {
	if method == utxo.Bitcoin {
		return h.config.Bitcoin
	}
	if method == utxo.Litecoin {
		return h.config.Litecoin
	}
	return nil
}

func (h *Handler) readUTXO(ctx context.Context, project, key string, byTrade bool) (utxo.Invoice, int, bool) {
	for _, rail := range []*utxo.Rail{h.config.Bitcoin, h.config.Litecoin} {
		if rail == nil {
			continue
		}
		order, err := rail.Get(ctx, project, key, byTrade)
		if errors.Is(err, orderstore.ErrMissing) {
			continue
		}
		if err != nil || !validTradeID(order.Trade) || project != "" && order.Project != project || byTrade && order.Trade != key || !byTrade && order.External != key {
			return utxo.Invoice{}, 503, true
		}
		return order, 200, true
	}
	return utxo.Invoice{}, 404, false
}

func utxoContract(method string) string {
	switch method {
	case utxo.Bitcoin:
		return "bitcoin-v1"
	case utxo.Litecoin:
		return "litecoin-v1"
	}
	return ""
}
func utxoAsset(method string) string {
	switch method {
	case utxo.Bitcoin:
		return "BTC"
	case utxo.Litecoin:
		return "LTC"
	}
	return ""
}

func utxoTerms(o utxo.Invoice) gin.H {
	return gin.H{"trade_id": o.Trade, "trade_type": o.Method, "payment_contract": utxoContract(o.Method), "network": o.Network, "crypto": utxoAsset(o.Method), "fiat": "USD", "decimals": 8,
		"money": o.USD, "rate": o.Rate, "amount": o.Amount(), "amount_raw": strconv.FormatInt(o.Atoms, 10), "address": o.Address, "address_raw": o.Script,
		"required_confirmations": o.Depth, "confirmations": o.Confirmations, "issue": o.Issue}
}

func utxoBuyer(o utxo.Invoice) gin.H {
	data := utxoTerms(o)
	data["last_eligible_height"], data["checked_height"] = o.LastHeight, o.CheckedHeight
	data["token"], data["actual_amount"], data["actual_amount_raw"] = o.Address, o.Amount(), data["amount_raw"]
	data["chain_id"], data["token_contract"], data["memo"], data["memo_required"] = nil, nil, nil, false
	data["status"], data["mode"], data["reselect"], data["rate_unit"] = orderStatus(o.State), "fixed", false, "USD/"+utxoAsset(o.Method)
	data["created_at"], data["expired_at"] = o.Created.Unix(), o.Expires.Unix()
	data["created_at_ms"], data["expires_at_ms"] = o.Created.UnixMilli(), o.Expires.UnixMilli()
	data["created_at_utc"], data["expired_at_utc"] = o.Created.Format(time.RFC3339Nano), o.Expires.Format(time.RFC3339Nano)
	return data
}
func (h *Handler) utxoOwner(o utxo.Invoice, detail bool) gin.H {
	data := utxoTerms(o)
	url := h.config.CheckoutOrigin + checkoutPrefix + o.Trade
	data["payment_url"], data["checkout_url"] = url, url
	data["project_id"], data["external_order_id"], data["created_at"] = o.Project, o.External, o.Created
	data["payment_state"], data["delivery_state"] = o.State, o.Delivery
	if detail {
		data["expires_at"], data["tx_hash"] = o.Expires, nil
		if o.State == "paid" {
			data["tx_hash"] = o.TxID
		}
	}
	return data
}
func (h *Handler) sendUTXOMerchant(c *gin.Context, o utxo.Invoice, status int, verified bool) {
	data := utxoBuyer(o)
	// Only an authenticated, explicitly bound POST receives the two
	// matching identifiers. Neither buyer JSON nor generic GET gets them.
	if verified {
		data["verified_receiver"] = gin.H{"project_id": o.Project, "callback_version": strconv.FormatInt(o.CallbackVersion, 10)}
	}
	data["external_order_id"], data["payment_url"] = o.External, h.config.CheckoutOrigin+checkoutPrefix+o.Trade
	data["payment_state"], data["received_amount"] = o.State, nil
	if o.State == "paid" {
		data["received_amount"], data["tx_hash"] = o.Amount(), o.TxID
	}
	c.JSON(status, gin.H{"code": status, "msg": "success", "data": data})
}
func (h *Handler) readUTXOOwner(c *gin.Context, r *http.Request, project, key string, detail bool) bool {
	o, status, handled := h.readUTXO(r.Context(), project, key, detail)
	if !handled {
		return false
	}
	if status != 200 {
		ownerError(c, status, "order_history_unavailable")
		return true
	}
	if h.authorizeOwner(c, r, project, "order_not_found") {
		c.JSON(200, gin.H{"code": 200, "data": h.utxoOwner(o, detail)})
	}
	return true
}
func (h *Handler) createUTXO(c *gin.Context, r *http.Request, rail *utxo.Rail, project, token string, intent orderstore.Intent, expected *utxo.ExpectedReceiver) {
	merchant := token != ""
	authorize := func(ctx context.Context, tx *sql.Tx, p string) error {
		if p != project {
			return owner.ErrUnauthorized
		}
		if merchant {
			return h.config.AuthorizeMerchantCreate(ctx, tx, token, p)
		}
		return h.config.AuthorizeOwnerCreate(ctx, tx, r, p)
	}
	var o utxo.Invoice
	var created bool
	var err error
	if expected != nil {
		o, created, err = rail.CreateBound(r.Context(), project, intent, authorize, *expected)
	} else {
		o, created, err = rail.Create(r.Context(), project, intent, authorize)
	}
	if err != nil {
		status, code := createError(err)
		if merchant {
			merchantError(c, status, code)
			return
		}
		switch {
		case errors.Is(err, owner.ErrUnauthorized):
			status, code = 403, "auth.session_expired"
		case errors.Is(err, owner.ErrNotFound):
			status, code = 404, "payment_not_available"
		case code == "intent_conflict":
			code = "payment_conflict"
		case code == "order_create_unavailable":
			code = "payment_unconfirmed"
		}
		ownerError(c, status, code)
		return
	}
	status := successStatus(created)
	if merchant {
		p, e := h.config.MerchantProject(r.Context(), token)
		if e != nil || p != project {
			merchantError(c, 503, "order_create_unavailable")
			return
		}
		h.sendUTXOMerchant(c, o, status, expected != nil)
	} else if h.authorizeOwner(c, r, project, "payment_not_available") {
		c.JSON(status, gin.H{"code": status, "data": h.utxoOwner(o, false)})
	}
}
