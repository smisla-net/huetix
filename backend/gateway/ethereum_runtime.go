package gateway

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"log/slog"
	"sync"
	"time"
)

type EthereumRuntimeConfig struct {
	DelegatedSchema                                                  bool
	NativeBuyerPreview                                               bool
	TokenBuyerPreview                                                bool
	Schema, USDC, Native, USDTIssuance, USDCIssuance, NativeIssuance bool
	SourceFile                                                       string
}
type ethSource interface {
	ethsource.Source
	VerifyToken(context.Context, string) error
}
type ethRuntime struct {
	delegated                         *delegatedRuntime
	nativeBuyerPreview                ethBuyerPreview
	buyerPreview                      ethTokenBuyerPreview
	nativeSource                      ethNativeSource
	db                                *sql.DB
	cfg                               EthereumRuntimeConfig
	source                            ethSource
	tokenSourceMode                   owner.EthereumTokenSourceMode
	quote, quoteUSDC, quoteNative     func(context.Context) (orderstore.TONQuote, error)
	span                              int64
	checked                           map[string]time.Time
	retry                             map[string]time.Time
	qualificationMu                   sync.RWMutex
	qualified                         map[string]string
	epoch                             string
	usdtCache, usdcCache, nativeCache ethQuoteCache
	quoteClock                        func() time.Time
}

func (w *Workers) ConfigureEthereum(cfg EthereumRuntimeConfig) error {
	return w.configureEthereum(cfg, "", false)
}
func (w *Workers) configureEthereum(cfg EthereumRuntimeConfig, endpoint string, workspace bool) error {
	if !cfg.Schema {
		return nil
	}
	rt := &ethRuntime{db: w.db, cfg: cfg, quote: CurrentTONUSDTQuote, quoteUSDC: currentEthereumUSDCQuote, quoteNative: currentEthereumNativeQuote, span: 128, epoch: rand.Text(),
		tokenSourceMode: owner.EthereumTokenSourceNotConfigured}
	w.eth = rt
	if cfg.SourceFile == "" && endpoint == "" {
		return errors.New("Ethereum source file unset")
	}
	rt.tokenSourceMode = owner.EthereumTokenSourceConfigurationRefused
	var e error
	openToken, openNative := ethsource.New, ethnative.New
	if workspace {
		openToken, openNative = ethsource.NewWorkspace, ethnative.NewWorkspace
	} else {
		endpoint, e = readRPCConfigFile(cfg.SourceFile)
		if e != nil {
			return errors.New("Ethereum source file unavailable")
		}
	}
	src, e := openToken(endpoint)
	if e != nil {
		return errors.New("Ethereum source file invalid")
	}
	rt.source = src
	rt.tokenSourceMode = owner.EthereumTokenSourcePrimaryOnly
	if cfg.Native {
		rt.nativeSource, e = openNative(endpoint)
		if e != nil {
			return errors.New("optional Ethereum native source unavailable")
		}
	}
	return nil
}
func (rt *ethRuntime) issuing(method string) bool {
	if rt == nil {
		return false
	}
	switch method {
	case ethrail.USDT:
		return rt.source != nil && rt.cfg.USDTIssuance
	case ethrail.USDC:
		return rt.source != nil && rt.cfg.USDC && rt.cfg.USDCIssuance
	case ethrail.Native:
		return rt.ordinaryNativeIssuing() || (rt.cfg.Native && rt.cfg.DelegatedSchema && rt.delegated != nil && rt.delegated.anyReady())
	default:
		return false
	}
}

func (rt *ethRuntime) tokenEpoch(method string) string {
	rt.qualificationMu.RLock()
	defer rt.qualificationMu.RUnlock()
	return rt.qualified[method]
}

type ethQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (rt *ethRuntime) ready(ctx context.Context, q ethQueryer, method, raw string, now time.Time) (bool, error) {
	return rt.readyAtEpoch(ctx, q, method, raw, now, rt.tokenEpoch(method))
}

func (rt *ethRuntime) readyAtEpoch(ctx context.Context, q ethQueryer, method, raw string, now time.Time, epoch string) (bool, error) {
	if epoch == "" {
		return false, nil
	}
	var ready bool
	check := `SELECT EXISTS(SELECT 1 FROM huetix_m0.eth_scan_watch
 WHERE checked_epoch=$4 AND method=$1 AND recipient_hex=$2 AND NOT held AND checked_at BETWEEN $3::timestamptz-interval '60 seconds' AND $3::timestamptz+interval '5 seconds'
 AND latest_time BETWEEN extract(epoch FROM $3::timestamptz)-60 AND extract(epoch FROM $3::timestamptz)+5 AND latest_height>=finalized_height AND finalized_height-cursor_height BETWEEN 0 AND 2 AND finalized_time BETWEEN extract(epoch FROM $3::timestamptz)-1800 AND extract(epoch FROM $3::timestamptz)+5`
	if method == ethrail.Native {
		check += ` AND native_code_epoch=$4 AND native_code_checked_at BETWEEN $3::timestamptz-interval '60 seconds' AND $3::timestamptz+interval '5 seconds'`
	}
	e := q.QueryRowContext(ctx, check+")", method, raw, now, epoch).Scan(&ready)
	return ready, e
}
func (rt *ethRuntime) ordinaryNativeIssuing() bool {
	return rt != nil && rt.cfg.Native && rt.cfg.NativeIssuance && rt.nativeSource != nil
}
func (rt *ethRuntime) store(origin string) *orderstore.EthereumStore {
	s := &orderstore.EthereumStore{DB: rt.db, Native: rt.cfg.Native, DelegatedSchema: rt.cfg.DelegatedSchema, CheckoutOrigin: origin, Issuance: rt.issuing,
		Quote: func(ctx context.Context, method string) (orderstore.EthereumQuote, error) {
			if !rt.issuing(method) {
				return orderstore.EthereumQuote{}, orderstore.ErrPaymentNotReady
			}
			q, e := rt.marketQuote(ctx, method)
			return orderstore.EthereumQuote{Rate: q.RateUSDPerAsset, ObservedAt: q.ObservedAt, SourceVersion: q.SourceVersion}, e
		},
		Ready: func(ctx context.Context, tx *sql.Tx, m, r string, t time.Time) (bool, error) {
			return rt.ready(ctx, tx, m, r, t)
		}}
	if rt.cfg.DelegatedSchema {
		s.NativeRoute = func(_ context.Context, project, recipient string) (orderstore.EthereumNativeRoute, bool, error) {
			r, ok := rt.delegated.route(project, recipient, rt.ordinaryNativeIssuing())
			return r, ok, nil
		}
	}
	return s
}
func (rt *ethRuntime) runSettlement(ctx context.Context) {
	for ctx.Err() == nil {
		bounded, stop := context.WithTimeout(ctx, 5*time.Second)
		worked, e := settlement.SettleEthereumNext(bounded, rt.db)
		stop()
		if e != nil && ctx.Err() == nil {
			slog.Warn("Ethereum durable settlement unavailable")
		}
		if worked && e == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
func (rt *ethRuntime) runScan(ctx context.Context) {
	pause := time.Duration(0)
	for ctx.Err() == nil {
		if pause > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(pause):
			}
		}
		bounded, stop := context.WithTimeout(ctx, 30*time.Second)
		more, e := rt.scanOnce(bounded)
		stop()
		switch {
		case e != nil:
			if pause < 12*time.Second {
				pause = 12 * time.Second
			} else if pause < time.Minute {
				pause *= 2
			}
			if t := ethsource.RetryAfter(e); t > pause {
				pause = t
			}
			if ctx.Err() == nil {
				slog.Warn("Ethereum watch retry", "delay", pause)
			}
		case more:
			pause = 100 * time.Millisecond
		default:
			pause = 12 * time.Second
		}
	}
}

type ethQuoteCache struct {
	mu      sync.Mutex
	saved   orderstore.TONQuote
	fetched time.Time
}

func (rt *ethRuntime) quoteNow() time.Time {
	if rt.quoteClock != nil {
		return rt.quoteClock()
	}
	return time.Now()
}

func (rt *ethRuntime) marketQuote(ctx context.Context, method string) (orderstore.TONQuote, error) {
	token, ok := ethrail.Lookup(method)
	if !ok {
		return orderstore.TONQuote{}, orderstore.ErrPaymentNotReady
	}
	cache, fetch := &rt.usdtCache, rt.quote
	if method == ethrail.USDC {
		cache, fetch = &rt.usdcCache, rt.quoteUSDC
	}
	if method == ethrail.Native {
		cache, fetch = &rt.nativeCache, rt.quoteNative
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	now := rt.quoteNow()
	valid := func(q orderstore.TONQuote) bool {
		return token.QuoteFresh(q.SourceVersion, q.ObservedAt, now)
	}
	if now.Sub(cache.fetched) <= 20*time.Second && valid(cache.saved) {
		return cache.saved, nil
	}
	if fetch == nil {
		return orderstore.TONQuote{}, orderstore.ErrPaymentNotReady
	}
	q, e := fetch(ctx)
	if e != nil {
		return orderstore.TONQuote{}, e
	}
	now = rt.quoteNow()
	if !valid(q) {
		return orderstore.TONQuote{}, orderstore.ErrPaymentNotReady
	}
	cache.saved = q
	cache.fetched = now
	return q, nil
}
