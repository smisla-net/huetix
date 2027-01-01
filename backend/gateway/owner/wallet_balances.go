package owner

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/bscrpc"
	"github.com/smisla-net/huetix/backend/gateway/tonsource"
)

type walletBalance struct {
	Project string            `json:"project"`
	Name    string            `json:"name"`
	Network string            `json:"network"`
	Address string            `json:"address"`
	Amounts map[string]string `json:"amounts"`
}

// This explicitly requested, read-only snapshot does not enter matching,
// valuation of an invoice, confirmation, or outbox processing.
func (s *Service) balances(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, `SELECT p.id,p.name,x.network,x.address FROM huetix_m0.projects p
 LEFT JOIN huetix_m0.ton_owners t ON (p.id,p.current_ton_owner_raw)=(t.project_id,t.owner_raw)
 LEFT JOIN huetix_m0.tron_recipients r ON (p.id,p.current_tron_recipient)=(r.project_id,r.recipient_hex)
 CROSS JOIN LATERAL (
 VALUES ('bsc',p.current_address),('ethereum',p.current_eth_recipient),('ton',t.friendly),('tron',r.recipient_base58)
 UNION ALL SELECT split_part(u.network,':',1),u.address FROM huetix_utxo.receivers u WHERE u.project_id=p.id
 ) x(network,address)
 WHERE p.owner_username=$1 AND ($2='' OR p.id=$2) AND x.address IS NOT NULL ORDER BY p.id,x.network LIMIT 97`, s.config.Username, c.Param("project_id"))
	if err != nil {
		unavailable(c)
		return
	}
	defer rows.Close()
	list := []walletBalance{}
	for rows.Next() {
		var w walletBalance
		if rows.Scan(&w.Project, &w.Name, &w.Network, &w.Address) != nil {
			unavailable(c)
			return
		}
		w.Amounts = map[string]string{}
		list = append(list, w)
	}
	if rows.Err() != nil || rows.Close() != nil {
		unavailable(c)
		return
	}
	more := len(list) > 96
	if more {
		list = list[:96]
	}
	if c.Request.Method == "POST" {
		var confirm struct {
			Read bool `json:"read"`
		}
		if !decodeBounded(c, &confirm, 64) || !confirm.Read {
			invalid(c)
			return
		}
		ltc := s.ltcCursor(c.Param("project_id"))
		var group sync.WaitGroup
		for _, net := range []string{"bsc", "ethereum", "tron", "ton", "bitcoin", "litecoin"} {
			group.Go(func() {
				if net == "litecoin" {
					ltcWalletBalances.load(ctx, list, ltc, requestLitecoinBalance)
					return
				}
				var credential string
				for i := range list {
					w := &list[i]
					if w.Network != net || ctx.Err() != nil {
						continue
					}
					if net == "tron" {
						if read := s.config.Sources.TRONBalance; read != nil {
							trx, usdt, err := read(ctx, w.Address)
							if err == nil {
								w.setAmount("TRX", trx, 6)
								w.setAmount("USDT", usdt, 6)
							}
						}
						continue
					}
					if credential == "" && net != "bitcoin" {
						if net == "bsc" && s.config.WorkspaceBSC != nil {
							v, e := s.config.WorkspaceBSC.Load(ctx)
							if e != nil {
								return
							}
							credential = v.Endpoint
						} else if s.config.Sources.Connection != nil {
							v, e := s.config.Sources.Connection(ctx, net)
							if e != nil {
								return
							}
							credential = v
						}
						if credential == "" {
							return
						}
					}
					w.load(ctx, credential)
				}
			})
		}
		group.Wait()
	}
	if s.workspaceAccess(c) {
		success(c, 200, gin.H{"wallets": list, "more": more, "at": time.Now().UTC()})
	}
}

func balanceRequest(ctx context.Context, endpoint, header, key string, body, out any) bool {
	return requestBalance(ctx, endpoint, header, key, body, out).ok
}

type balanceReadResult struct {
	ok, limited bool
	retryAfter  string
}

func requestBalance(ctx context.Context, endpoint, header, key string, body, out any) balanceReadResult {
	dial, err := bscrpc.DialContext(endpoint)
	if err != nil {
		return balanceReadResult{}
	}
	transport := &http.Transport{DialContext: dial, DisableKeepAlives: true, MaxResponseHeaderBytes: 16384}
	defer transport.CloseIdleConnections()
	client := http.Client{Transport: transport, Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return readBalance(ctx, &client, endpoint, header, key, body, out)
}

func readBalance(ctx context.Context, client *http.Client, endpoint, header, key string, body, out any) balanceReadResult {
	method := "GET"
	var err error
	var data []byte
	if body != nil {
		method = "POST"
		data, err = json.Marshal(body)
		if err != nil {
			return balanceReadResult{}
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(data))
	if err != nil {
		return balanceReadResult{}
	}
	if header != "" {
		req.Header.Set(header, key)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req)
	if err != nil {
		return balanceReadResult{}
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusTooManyRequests {
		return balanceReadResult{limited: true, retryAfter: res.Header.Get("Retry-After")}
	}
	if res.StatusCode != http.StatusOK {
		return balanceReadResult{}
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 512<<10))
	return balanceReadResult{ok: err == nil && len(raw) < 512<<10 && json.Unmarshal(raw, out) == nil}
}

func balanceDecimal(raw string, places int) string {
	if raw == "" || len(raw) > 80 || strings.Trim(raw, "0123456789") != "" {
		return ""
	}
	v := strings.TrimLeft(raw, "0")
	if v == "" {
		return "0"
	}
	if len(v) <= places {
		v = strings.Repeat("0", places-len(v)+1) + v
	}
	at := len(v) - places
	return strings.TrimRight(strings.TrimRight(v[:at]+"."+v[at:], "0"), ".")
}

func (w *walletBalance) setAmount(symbol, raw string, scale int) {
	if amount := balanceDecimal(raw, scale); amount != "" {
		w.Amounts[symbol] = amount
	}
}

type confirmedAddressBalance struct {
	Address string `json:"address"`
	Stats   struct {
		Funded *int64 `json:"funded_txo_sum"`
		Spent  *int64 `json:"spent_txo_sum"`
	} `json:"chain_stats"`
}

func (w *walletBalance) applyConfirmed(coin string, result confirmedAddressBalance) {
	funded, spent := result.Stats.Funded, result.Stats.Spent
	if w.Address == "" || result.Address != w.Address || funded == nil || spent == nil || *spent < 0 || *funded < *spent {
		return
	}
	w.setAmount(coin, big.NewInt(*funded-*spent).String(), 8)
}

func (w *walletBalance) load(ctx context.Context, key string) {
	set := w.setAmount
	a := w.Address
	switch w.Network {
	case "bitcoin":
		var resp confirmedAddressBalance
		if balanceRequest(ctx, "https://blockstream.info/api/address/"+url.PathEscape(a), "", "", nil, &resp) {
			w.applyConfirmed("BTC", resp)
		}
	case "ton":
		var native struct {
			OK     bool        `json:"ok"`
			Result json.Number `json:"result"`
		}
		if balanceRequest(ctx, "https://toncenter.com/api/v2/getAddressBalance?address="+url.QueryEscape(a), "X-API-Key", key, nil, &native) && native.OK {
			set("TON", native.Result.String(), 9)
		}
		var tokens struct {
			Wallets []struct {
				Balance json.Number `json:"balance"`
			} `json:"jetton_wallets"`
		}
		if balanceRequest(ctx, "https://toncenter.com/api/v3/jetton/wallets?owner_address="+url.QueryEscape(a)+"&jetton_address="+url.QueryEscape(tonsource.USDTMaster), "X-API-Key", key, nil, &tokens) && len(tokens.Wallets) == 1 {
			set("USDT", tokens.Wallets[0].Balance.String(), 6)
		}
	case "ethereum", "bsc":
		if !addressPattern.MatchString(a) {
			return
		}
		rpc := func(method string, args []any) string {
			var v struct {
				ID     int    `json:"id"`
				Result string `json:"result"`
				Error  any    `json:"error"`
			}
			if !balanceRequest(ctx, key, "", "", gin.H{"jsonrpc": "2.0", "id": 1, "method": method, "params": args}, &v) || v.ID != 1 || v.Error != nil || !strings.HasPrefix(v.Result, "0x") || len(v.Result) > 66 {
				return ""
			}
			n, ok := new(big.Int).SetString(v.Result[2:], 16)
			if !ok || n.Sign() < 0 {
				return ""
			}
			return n.String()
		}
		coin, chain, scale := "ETH", "1", 6
		usdt, usdc := "0xdac17f958d2ee523a2206206994597c13d831ec7", "0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48"
		if w.Network == "bsc" {
			coin, chain, scale = "BNB", "56", 18
			usdt, usdc = "0x55d398326f99059ff775485246999027b3197955", "0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d"
		}
		if rpc("eth_chainId", []any{}) != chain {
			return
		}
		set(coin, rpc("eth_getBalance", []any{a, "latest"}), 18)
		for name, contract := range map[string]string{"USDT": usdt, "USDC": usdc} {
			set(name, rpc("eth_call", []any{gin.H{"to": contract, "data": "0x70a08231" + strings.Repeat("0", 24) + a[2:]}, "latest"}), scale)
		}
	}
}
