package orderhttp

import (
	"math/big"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
)

func isEthereum(s string) bool { _, ok := ethrail.Lookup(ethrail.Canonical(s)); return ok }

func isEthereumToken(s string) bool { return s == ethrail.USDT || s == ethrail.USDC }

var ethPaidHash = regexp.MustCompile(`^0x[0-9a-f]{64}$`)

func validEthereum(o TRONInvoice) bool {
	token, ok := ethrail.Lookup(o.Method)
	if !ok || o.Network != ethrail.Network || o.TokenContract != token.Contract || o.Policy != token.AmountPolicy() || o.QuoteSource != token.QuoteSource || o.QuoteAt.IsZero() || o.CreatedAt.IsZero() || o.CreatedAt.Nanosecond() != 0 || !o.ExpiresAt.Equal(o.CreatedAt.Add(20*time.Minute)) || !projectPattern.MatchString(o.ProjectID) || !validReference(o.ExternalOrderID) || !validTradeID(o.TradeID) || orderStatus(o.Status) == 0 || (o.Status == "paid" && !ethPaidHash.MatchString(o.TxID)) || (o.Status != "paid" && o.TxID != "") {
		return false
	}
	raw, display, e := ethrail.Recipient(o.Recipient)
	if e != nil || raw != o.RecipientHex || display != o.Recipient {
		return false
	}
	usd, u := tronMoney(o.PriceUSD)
	r, rok := tronMoney(o.Rate)
	base, b := tronMoney(o.Base)
	adj, a := tronMoney(o.Adjustment)
	amt, m := tronMoney(o.Amount)
	if !u || !rok || !b || !a || !m || usd.Sign() <= 0 || r.Sign() <= 0 {
		return false
	}
	stepScale := big.NewRat(token.OfferScale()/token.StepRaw(), 1)
	cents := new(big.Rat).Mul(new(big.Rat).Quo(usd, r), stepScale)
	cents.Add(cents, big.NewRat(1, 2))
	k := new(big.Int).Quo(cents.Num(), cents.Denom())
	if k.Sign() == 0 {
		k.SetInt64(1)
	}
	ru := new(big.Rat).Mul(amt, big.NewRat(token.OfferScale(), 1))
	return base.Cmp(new(big.Rat).SetFrac(k, stepScale.Num())) == 0 && adj.Sign() >= 0 && new(big.Rat).Mul(adj, stepScale).Cmp(big.NewRat(100, 1)) <= 0 && new(big.Rat).Mul(adj, stepScale).IsInt() && amt.Cmp(new(big.Rat).Add(base, adj)) == 0 && ru.IsInt() && ru.Num().BitLen() <= 256 && ru.Num().String() == o.Raw
}
func ethereumWire(o TRONInvoice) gin.H {
	token, _ := ethrail.Lookup(o.Method)
	var contract any
	if token.Contract != "" {
		contract = token.Contract
	}
	v := gin.H{"trade_id": o.TradeID, "trade_type": o.Method, "network": o.Network, "chain_id": 1, "token_contract": contract, "decimals": token.Decimals(), "crypto": token.Symbol, "fiat": "USD", "money": o.PriceUSD, "rate": o.Rate, "rate_unit": "USD/" + token.Symbol, "quote_source": o.QuoteSource, "quote_observed_at": o.QuoteAt.UTC().Format(time.RFC3339Nano), "base_amount": o.Base, "adjustment_amount": o.Adjustment, "amount": o.Amount, "amount_raw": o.Raw, "address": o.Recipient, "address_raw": o.RecipientHex, "amount_policy": o.Policy, "payment_contract": "ethereum-amount-v1", "memo_required": false, "memo": nil, "status": orderStatus(o.Status), "mode": "fixed", "reselect": false, "created_at": o.CreatedAt.Unix(), "expired_at": o.ExpiresAt.Unix(), "created_at_utc": o.CreatedAt.UTC().Format(time.RFC3339), "expired_at_utc": o.ExpiresAt.UTC().Format(time.RFC3339)}
	if o.Status == "paid" {
		v["tx_hash"] = o.TxID
		v["trade_url"] = "https://etherscan.io/tx/" + o.TxID
	}
	return v
}
