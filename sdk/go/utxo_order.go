package merchant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
)

// UTXOOrderInput pins a receiver configured in the merchant's own trusted
// settings. Network selects the method and contract. None of these fields
// can assign an address, choose a different project or change a webhook.
type UTXOOrderInput struct {
	ExternalOrderID, Money      string
	ProjectID, Network, Address string
	CallbackVersion             int64
}

// UTXOOrder is a checked POST result. Save the original intent and these
// terms before showing a link. A replay is not a newly bound customer order.
type UTXOOrder struct {
	Saved                                Order
	ProjectID                            string
	CallbackVersion                      int64
	LastEligibleHeight, CheckedHeight    int64
	RequiredConfirmations, Confirmations int64
	Issue                                string
}

// FreshCheckout returns a candidate URL only for a new, unobserved,
// payable invoice. The merchant must still confirm its own durable binding.
func (o UTXOOrder) FreshCheckout() (string, bool) {
	s := o.Saved
	if s.Created == nil || !*s.Created || s.Status != Waiting || o.Issue != "" || o.Confirmations != 0 ||
		o.CheckedHeight < 1 || o.CheckedHeight >= o.LastEligibleHeight || s.PaymentURL == "" {
		return "", false
	}
	return s.PaymentURL, true
}

type utxoProfile struct {
	method, contract, asset, hrp string
	window                       int64
	maxAtoms                     uint64
}

func mainUTXONetwork(network string) (utxoProfile, bool) {
	switch network {
	case "bitcoin:main":
		return utxoProfile{"bitcoin.btc", "bitcoin-v1", "BTC", "bc", 6, 2_100_000_000_000_000}, true
	case "litecoin:main":
		return utxoProfile{"litecoin.ltc", "litecoin-v1", "LTC", "ltc", 24, 8_400_000_000_000_000}, true
	default:
		return utxoProfile{}, false
	}
}

// The ordinary client can also read the private regtest profiles. Neither
// guarded mainnet checkout nor paid verification uses this wider allowlist.
func orderUTXONetwork(network string) (utxoProfile, bool) {
	switch network {
	case "bitcoin:regtest":
		p, _ := mainUTXONetwork("bitcoin:main")
		p.hrp = "bcrt"
		return p, true
	case "litecoin:regtest":
		p, _ := mainUTXONetwork("litecoin:main")
		p.hrp = "rltc"
		return p, true
	default:
		return mainUTXONetwork(network)
	}
}

// CreateUTXOOrder sends one guarded POST. An unverified response, including
// a success without the acknowledgement, is an unknown outcome. Never
// downgrade to an unguarded request or change the reference on retry.
func (c *Client) CreateUTXOOrder(ctx context.Context, in UTXOOrderInput) (UTXOOrder, error) {
	profile, ok := mainUTXONetwork(in.Network)
	if c == nil || c.http == nil || ctx == nil || !ok || !validRef(in.ExternalOrderID) ||
		!positiveMoney(usdPattern, in.Money) || !projectPattern.MatchString(in.ProjectID) ||
		!validUTXORecipient(profile.hrp, in.Address) || in.CallbackVersion < 1 {
		return UTXOOrder{}, errors.New("invalid UTXO order or receiver")
	}
	version := strconv.FormatInt(in.CallbackVersion, 10)
	body, err := json.Marshal(map[string]string{
		"external_order_id": in.ExternalOrderID, "money": in.Money, "fiat": "USD",
		"trade_type": profile.method, "payment_contract": profile.contract,
		"expected_project_id": in.ProjectID, "expected_network": in.Network,
		"expected_address": in.Address, "expected_callback_version": version,
	})
	if err != nil || len(body) > 2048 {
		return UTXOOrder{}, errors.New("invalid UTXO request")
	}
	reply, err := c.exchange(ctx, http.MethodPost, orderPath, body)
	if err != nil {
		return UTXOOrder{}, err
	}
	created := reply.status == http.StatusCreated
	data, _ := reply.data.(map[string]any)
	ack, _ := data["verified_receiver"].(map[string]any)
	o, ok := decodeOrder(data, c.origin, in.ExternalOrderID, profile.method, in.Money, &created, profile.contract)
	if !ok || len(ack) != 2 || ack["project_id"] != in.ProjectID || ack["callback_version"] != version ||
		o.Address != in.Address || o.Network == nil || *o.Network != in.Network {
		return UTXOOrder{}, reply.invalid("invalid_order_response", true)
	}
	result, ok := utxoProgress(data, o)
	if !ok || created && (o.Status != Waiting || result.Confirmations != 0 || result.LastEligibleHeight-result.CheckedHeight != profile.window) {
		return UTXOOrder{}, reply.invalid("invalid_order_response", true)
	}
	result.ProjectID, result.CallbackVersion = in.ProjectID, in.CallbackVersion
	return result, nil
}

// Enforce the network-specific wire contract on ordinary Create and Get
// as well. The shop trusts the saved quote, never computes a new price.
func validUTXOOrder(data map[string]any, o Order, requestedContract string) bool {
	if o.TradeType != "bitcoin.btc" && o.TradeType != "litecoin.ltc" {
		// On GET there is no requested method to catch a contradictory tag.
		if o.Network != nil {
			if _, known := orderUTXONetwork(*o.Network); known {
				return false
			}
		}
		return o.PaymentContract == nil || *o.PaymentContract != "bitcoin-v1" && *o.PaymentContract != "litecoin-v1"
	}
	if o.Network == nil || o.PaymentContract == nil || o.Decimals == nil || *o.Decimals != 8 ||
		o.AmountRaw == nil || o.MemoRequired == nil || *o.MemoRequired || o.PaymentURI != nil {
		return false
	}
	p, ok := orderUTXONetwork(*o.Network)
	if !ok {
		return false
	}
	script := utxoRecipientScript(p.hrp, o.Address)
	if script == "" || p.method != o.TradeType || p.asset != o.Crypto || p.contract != *o.PaymentContract ||
		o.Created != nil && requestedContract != p.contract || o.RateUnit != "USD/"+p.asset ||
		data["token"] != o.Address || data["actual_amount"] != o.Amount || data["actual_amount_raw"] != *o.AmountRaw ||
		data["reselect"] != false || data["address_raw"] != script {
		return false
	}
	for _, key := range []string{"chain_id", "token_contract", "memo"} {
		if value, present := data[key]; !present || value != nil {
			return false
		}
	}
	rate, valid := paidV1Decimal(o.Rate, 8)
	if !validUTXOMoney(o.Money, o.Amount, *o.AmountRaw, 294, p.maxAtoms) || !valid || rate != o.Rate {
		return false
	}
	_, ok = utxoProgress(data, o)
	return ok
}

func utxoProgress(data map[string]any, o Order) (UTXOOrder, bool) {
	height := func(key string) int64 {
		v, _ := data[key].(json.Number)
		n, err := strconv.ParseInt(v.String(), 10, 32)
		if err != nil || n < 0 || strconv.FormatInt(n, 10) != v.String() {
			return -1
		}
		return n
	}
	issue, ok := data["issue"].(string)
	result := UTXOOrder{Saved: o, Issue: issue, LastEligibleHeight: height("last_eligible_height"),
		CheckedHeight: height("checked_height"), RequiredConfirmations: height("required_confirmations"), Confirmations: height("confirmations")}
	if !ok || result.LastEligibleHeight < 1 || result.CheckedHeight < 0 || result.RequiredConfirmations < 2 ||
		result.RequiredConfirmations > 144 || result.Confirmations < 0 || result.Confirmations > result.CheckedHeight {
		return UTXOOrder{}, false
	}
	switch issue {
	case "", "source_unavailable", "ambiguous", "reorg", "late", "orphaned":
	default:
		return UTXOOrder{}, false
	}
	received, hasReceived := data["received_amount"]
	tx, hasTx := data["tx_hash"]
	if !hasReceived {
		return UTXOOrder{}, false
	}
	switch o.Status {
	case Paid:
		hash, _ := tx.(string)
		if data["payment_state"] != "paid" || received != o.Amount || !paidUTXOTx.MatchString(hash) ||
			issue != "source_unavailable" && issue != "reorg" && (issue != "" || result.Confirmations < result.RequiredConfirmations) {
			return UTXOOrder{}, false
		}
	case Waiting, Expired:
		if received != nil || hasTx || o.Status == Waiting && data["payment_state"] != "waiting" ||
			o.Status == Expired && (data["payment_state"] != "expired" || result.CheckedHeight < result.LastEligibleHeight) {
			return UTXOOrder{}, false
		}
	default:
		return UTXOOrder{}, false
	}
	return result, true
}
