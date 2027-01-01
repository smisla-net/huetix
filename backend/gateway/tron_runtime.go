package gateway

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/networksettings"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/tron"
	"github.com/smisla-net/huetix/backend/gateway/tronquote"
	"github.com/smisla-net/huetix/backend/gateway/tronrail"
	"github.com/smisla-net/huetix/backend/gateway/tronscan"
)

type TRONRuntimeConfig struct {
	Schema, USDTIssuance, TRXIssuance, BuyerPreview bool
	RequestSample                                   bool
	APIKeyFile                                      string
	ForwardPollSeconds                              string
}

type tronTRXMarket interface {
	Qualify(context.Context) error
	Quote(context.Context) (tronquote.Quote, error)
}

type tronRuntime struct {
	db        *sql.DB
	src       tronscan.Source
	scanner   *tronscan.Worker
	preview   *tronBuyerPreview
	quoteTRX  tronTRXMarket
	trxRetry  atomic.Bool
	quoteUSDT func(context.Context) (orderstore.TONQuote, error)
	cfg       TRONRuntimeConfig
}

func (w *Workers) ConfigureTRON(cfg TRONRuntimeConfig) error {
	return w.ConfigureTRONContext(context.Background(), cfg)
}

// ConfigureTRONContext binds the optional observation to the application lifetime.
// Call before exposing the HTTP handler or starting the workers.
func (w *Workers) ConfigureTRONContext(ctx context.Context, cfg TRONRuntimeConfig) error {
	return w.configureTRON(ctx, cfg, "")
}
func (w *Workers) configureTRON(ctx context.Context, cfg TRONRuntimeConfig, secret string) error {
	if !cfg.Schema {
		return nil
	}
	rt := &tronRuntime{db: w.db, cfg: cfg}
	w.tron = rt // Schema reads and settlement survive source errors or issuance OFF.
	if cfg.APIKeyFile == "" && secret == "" {
		return errors.New("optional TRON source not configured")
	}
	workspace := secret != ""
	client := tron.NewWorkspaceClient
	if !workspace {
		client = tron.NewClient
		var err error
		secret, err = readRPCConfigFile(cfg.APIKeyFile)
		if err != nil {
			return errors.New("optional TRON source key unavailable")
		}
	}
	src, err := client(secret)
	if err != nil {
		return errors.New("optional TRON source configuration refused")
	}
	if cfg.RequestSample {
		src.EnableRequestSample(ctx)
	}
	rt.src = src
	if workspace || cfg.BuyerPreview {
		tronscan.BindPreviewQuotaHold(w.db, src)
	}
	if cfg.BuyerPreview {
		rt.preview = &tronBuyerPreview{db: w.db, source: src}
	}
	rt.scanner = tronscan.NewWorker(w.db, src)
	if workspace && cfg.ForwardPollSeconds == "" {
		rt.scanner = tronscan.NewWorkspaceWorker(w.db, src)
	} else if cfg.ForwardPollSeconds != "" {
		seconds, configErr := strconv.Atoi(cfg.ForwardPollSeconds)
		if configErr == nil {
			if worker, workerErr := tronscan.NewWorkerWithForwardPoll(w.db, src, seconds); workerErr == nil {
				rt.scanner = worker
			} else {
				configErr = workerErr
			}
		}
		// A misconfigured optimization must not interrupt outstanding payments.
		if configErr != nil {
			slog.Warn("invalid HUETIX_M0_TRON_FORWARD_POLL_SECONDS; using the default 10 seconds")
		}
	}
	rt.quoteTRX = tronquote.New()
	rt.quoteUSDT = CurrentTONUSDTQuote
	return nil
}

func (rt *tronRuntime) walletBalance(ctx context.Context, recipient string) (string, string, error) {
	source, ok := rt.src.(interface {
		AccountBalance(context.Context, string) (string, string, error)
	})
	if !ok {
		return "", "", networksettings.ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var permitted bool
	err := rt.db.QueryRowContext(ctx, `SELECT NOT held AND retry_at<=clock_timestamp()
		FROM huetix_m0.tron_scan_health WHERE singleton`).Scan(&permitted)
	if err != nil || !permitted {
		return "", "", networksettings.ErrUnavailable
	}
	return source.AccountBalance(ctx, recipient)
}

func (rt *tronRuntime) quotaRetryAt() time.Time {
	if source, ok := rt.src.(interface{ QuotaRetryAt() time.Time }); ok {
		return source.QuotaRetryAt()
	}
	return time.Time{}
}

func (rt *tronRuntime) issuing(method string) bool {
	if rt == nil || rt.src == nil {
		return false
	}
	switch method {
	case tronrail.USDT:
		return rt.cfg.USDTIssuance
	case tronrail.TRX:
		return rt.cfg.TRXIssuance
	default:
		return false
	}
}

func (rt *tronRuntime) fetchQuote(ctx context.Context, method string) (orderstore.TRONQuote, error) {
	return rt.readQuote(ctx, method, nil)
}

type trxQuoteRetry struct {
	busy    *atomic.Bool
	current func() bool
}

func (r *trxQuoteRetry) active() bool {
	return r.current == nil || r.current()
}

func (rt *tronRuntime) readQuote(ctx context.Context, method string, retry *trxQuoteRetry) (orderstore.TRONQuote, error) {
	if !rt.issuing(method) {
		return orderstore.TRONQuote{}, orderstore.ErrPaymentNotReady
	}
	switch method {
	case tronrail.USDT:
		if rt.quoteUSDT == nil {
			return orderstore.TRONQuote{}, orderstore.ErrPaymentNotReady
		}
		v, e := rt.quoteUSDT(ctx)
		if e != nil || v.SourceVersion != "coinbase-exchange-usdt-usd-ticker-v1" {
			return orderstore.TRONQuote{}, orderstore.ErrPaymentNotReady
		}
		return orderstore.TRONQuote{Rate: v.RateUSDPerAsset, SourceVersion: v.SourceVersion, ObservedAt: v.ObservedAt}, nil
	case tronrail.TRX:
		v, e := rt.quoteTRX.Quote(ctx)
		if retry != nil && e == tronquote.ErrStale {
			v, e = retry.read(ctx, rt.quoteTRX)
		}
		if e != nil {
			return orderstore.TRONQuote{}, orderstore.ErrPaymentNotReady
		}
		return orderstore.TRONQuote{Rate: v.RateUSDPerAsset, SourceVersion: v.SourceVersion, ObservedAt: v.ObservedAt}, nil
	default:
		return orderstore.TRONQuote{}, orderstore.ErrPaymentNotReady
	}
}

// A new trade may arrive after an otherwise valid but old observation.
// The store has already released its admission transaction. One caller per
// installation can wait, outside the source lock, before the final write checks.
func (r *trxQuoteRetry) read(ctx context.Context, market tronTRXMarket) (tronquote.Quote, error) {
	const (
		delay        = 5 * time.Second
		readBudget   = 6 * time.Second
		writeReserve = 3 * time.Second
	)
	end, ok := ctx.Deadline()
	if !ok || ctx.Err() != nil || time.Until(end) < delay+readBudget+writeReserve {
		return tronquote.Quote{}, tronquote.ErrStale
	}
	if !r.active() || !r.busy.CompareAndSwap(false, true) {
		return tronquote.Quote{}, tronquote.ErrStale
	}
	defer r.busy.Store(false)
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return tronquote.Quote{}, ctx.Err()
	case <-timer.C:
	}
	if ctx.Err() != nil || time.Until(end) < readBudget+writeReserve || !r.active() {
		return tronquote.Quote{}, tronquote.ErrStale
	}
	read, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	q, err := market.Quote(read)
	if read.Err() != nil {
		return tronquote.Quote{}, read.Err()
	}
	return q, err
}

// Require both the exact running source's observation and all existing durable
// checks. This has no external I/O and never fences recovery or old invoices.
func (rt *tronRuntime) receivingReady(ctx context.Context, db tronscan.Querier, method, recipient string, now time.Time) (bool, error) {
	if rt == nil || rt.src == nil || !rt.quotaRetryAt().IsZero() {
		return false, nil
	}
	ready, err := rt.scanner.ObservedReady(ctx, db, method, recipient, now)
	return ready && rt.quotaRetryAt().IsZero(), err
}

func (rt *tronRuntime) store(origin string) *orderstore.TRONStore {
	return rt.storeWithRetry(origin, trxQuoteRetry{busy: &rt.trxRetry})
}

func (rt *tronRuntime) storeWithRetry(origin string, retry trxQuoteRetry) *orderstore.TRONStore {
	return &orderstore.TRONStore{
		DB: rt.db, CheckoutOrigin: origin, Issuance: rt.issuing,
		Quote: func(ctx context.Context, method string) (orderstore.TRONQuote, error) {
			return rt.readQuote(ctx, method, &retry)
		},
		Ready: func(ctx context.Context, tx *sql.Tx, method, recipient string, now time.Time) (bool, error) {
			return rt.receivingReady(ctx, tx, method, recipient, now)
		},
		RegisterWindow: tronscan.RegisterOrderWindow,
	}
}

func (rt *tronRuntime) qualifyTRX(ctx context.Context) {
	if !rt.issuing(tronrail.TRX) {
		return
	}
	for {
		bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := rt.quoteTRX.Qualify(bounded)
		cancel()
		if err == nil {
			return
		}
		t := time.NewTimer(time.Minute)
		select {
		case <-ctx.Done():
			if !t.Stop() {
				<-t.C
			}
			return
		case <-t.C:
		}
	}
}

func (rt *tronRuntime) settle(ctx context.Context) {
	for ctx.Err() == nil {
		bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
		worked, err := settlement.SettleTRONNext(bounded, rt.db)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("TRON settlement from durable inbox unavailable")
		}
		if err == nil && worked {
			continue
		}
		t := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			if !t.Stop() {
				<-t.C
			}
			return
		case <-t.C:
		}
	}
}
