package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

// The real authenticated owner handler observes both ordinary methods. The
// source stays verified while USDC ages out waiting for its healthy peer.
func TestEthereumOwnerQuoteFreshnessAtResponse(t *testing.T) {
	sqlFixture := &leaseDB{t: t}
	db := sql.OpenDB(sqlFixture)
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	at := time.Now().UTC().Truncate(time.Second)
	var clock atomic.Int64
	clock.Store(at.UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	started := make(chan struct{})
	var usdcCalls atomic.Int32
	rt := &ethRuntime{db: db, epoch: "selector-quote-fixture",
		cfg:          EthereumRuntimeConfig{USDC: true, USDCIssuance: true, Native: true, NativeIssuance: true},
		source:       &ethsource.Client{}, // no worker, RPC or external provider
		nativeSource: struct{ ethNativeSource }{},
		quoteClock:   now,
	}
	observed := at.Add(-59 * time.Second)
	rt.quoteUSDC = func(context.Context) (orderstore.TONQuote, error) {
		if usdcCalls.Add(1) != 1 {
			// The later Create cannot obtain a replacement quote.
			return orderstore.TONQuote{}, orderstore.ErrPaymentNotReady
		}
		close(started)
		return orderstore.TONQuote{RateUSDPerAsset: "1", SourceVersion: ethrail.USDCQuote, ObservedAt: observed}, nil
	}
	rt.quoteNative = func(ctx context.Context) (orderstore.TONQuote, error) {
		select {
		case <-started:
		case <-ctx.Done():
			return orderstore.TONQuote{}, ctx.Err()
		}
		// USDC closes started inside the cache lock before returning. Acquiring
		// it here proves the old sample actually passed the cache check first.
		rt.usdcCache.mu.Lock()
		saved := rt.usdcCache.saved
		rt.usdcCache.mu.Unlock()
		if !saved.ObservedAt.Equal(observed) || saved.SourceVersion != ethrail.USDCQuote {
			return orderstore.TONQuote{}, errors.New("USDC was not initially fresh")
		}
		clock.Store(at.Add(2 * time.Second).UnixNano())
		return orderstore.TONQuote{RateUSDPerAsset: "2000", SourceVersion: ethrail.NativeQuote, ObservedAt: now()}, nil
	}
	rt.setVerified(ethrail.USDC, true)
	rt.setVerified(ethrail.Native, true)
	sqlFixture.epochByWatch = map[[2]string]string{
		{ethrail.USDC, leaseAddrA}:   rt.tokenEpoch(ethrail.USDC),
		{ethrail.Native, leaseAddrA}: rt.tokenEpoch(ethrail.Native),
		{ethrail.Native, leaseAddrB}: rt.tokenEpoch(ethrail.Native),
	}
	call := mountLeaseOwner(t, db, rt)
	get := func(project string) owner.EthereumProjectState {
		t.Helper()
		w := call("GET", "/api/admin/projects/"+project+"/ethereum-address", "", http.StatusOK)
		var body struct{ Data owner.EthereumProjectState }
		if json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Data.ProjectID != project ||
			!body.Data.CallbackCompatible || body.Data.USDC == nil || body.Data.ETH == nil {
			t.Fatal("expected stock Ethereum selector facts")
		}
		return body.Data
	}
	a, b := get(leaseA), get(leaseB)
	healthy := owner.EthereumMethodState{IssuanceEnabled: true, ReceivingReady: true, QuoteReady: true}
	wantStale := owner.EthereumMethodState{IssuanceEnabled: true, ReceivingReady: true}
	if *a.USDC != wantStale || *a.ETH != healthy || *b.ETH != healthy || b.USDC.ReceivingReady ||
		usdcCalls.Load() != 1 || sqlFixture.begins != 0 {
		t.Fatalf("only A's stale USDC quote should be hidden: A=%+v nativeA=%+v nativeB=%+v", *a.USDC, *a.ETH, *b.ETH)
	}
	body := `{"external_order_id":"` + leaseRef + `","amount":"0.10","trade_type":"usdc.erc20","payment_contract":"ethereum-amount-v1"}`
	r := call("POST", "/api/admin/projects/"+leaseA+"/payments", body, http.StatusServiceUnavailable)
	var refused struct {
		Error struct{ Code string }
	}
	if json.Unmarshal(r.Body.Bytes(), &refused) != nil || refused.Error.Code != "payment_not_ready" ||
		usdcCalls.Load() != 2 || sqlFixture.begins != 1 || sqlFixture.rollbacks != 1 ||
		sqlFixture.locks != 1 || sqlFixture.missing != 1 {
		t.Fatal("ordinary Create must not reserve or write when the replacement quote is unavailable")
	}
}
