package gateway

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

func (rt *ethRuntime) ownerConfig() *owner.EthereumProjectConfig {
	if rt == nil {
		return nil
	}
	return &owner.EthereumProjectConfig{
		Get: func(ctx context.Context, project string) (owner.EthereumProjectState, error) {
			p, err := rt.projectState(ctx, project)
			if err != nil {
				return owner.EthereumProjectState{}, err
			}
			state := owner.EthereumProjectState{ProjectID: project, Address: p.Display, AddressHex: p.Raw,
				CallbackCompatible: p.CallbackCompatible, TokenSourceMode: rt.tokenSourceMode}
			if rt.cfg.USDC {
				state.USDC = &owner.EthereumMethodState{}
			}
			if rt.cfg.Native {
				state.ETH = &owner.EthereumMethodState{}
			}
			if p.Raw == "" {
				return state, nil
			}
			states := map[string]*owner.EthereumMethodState{ethrail.USDT: &state.USDT}
			if state.ETH != nil {
				states[ethrail.Native] = state.ETH
			}
			if state.USDC != nil {
				states[ethrail.USDC] = state.USDC
			}
			delegatedNative := state.ETH != nil && rt.cfg.DelegatedSchema && rt.delegated != nil && rt.delegated.active[project] != ""
			var nativeRoute delegatedRouteState
			ordinaryEpochs := make(map[string]string, len(states))
			qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			for m, v := range states {
				if m == ethrail.Native && delegatedNative {
					nativeRoute = rt.delegated.routeState(project, p.Raw, false)
					v.IssuanceEnabled = nativeRoute.certified()
					v.ReceivingReady = nativeRoute.allowed && p.CallbackCompatible
					continue
				}
				v.IssuanceEnabled = rt.issuing(m)
				if m == ethrail.Native {
					v.IssuanceEnabled = rt.ordinaryNativeIssuing()
				}
				epoch := rt.tokenEpoch(m)
				ready, e := rt.readyAtEpoch(ctx, rt.db, m, p.Raw, time.Now().UTC(), epoch)
				if e != nil {
					return owner.EthereumProjectState{}, e
				}
				v.ReceivingReady = v.IssuanceEnabled && ready && p.CallbackCompatible
				if v.ReceivingReady {
					ordinaryEpochs[m] = epoch
				}
			}
			// A slow/unavailable USDC quote cannot consume USDT's readiness budget.
			quotes := make(map[string]*orderstore.TONQuote, len(states))
			var wg sync.WaitGroup
			for m, v := range states {
				if !v.ReceivingReady {
					continue
				}
				sample := new(orderstore.TONQuote)
				quotes[m] = sample
				wg.Go(func() {
					if q, qe := rt.marketQuote(qctx, m); qe == nil {
						*sample = q
					}
				})
			}
			wg.Wait()
			if delegatedNative && state.ETH.ReceivingReady {
				// A durable hold or full proof queue can outlive a cached route.
				// Check after quotes, then recheck the same route and lease below.
				readCtx, stop := context.WithTimeout(ctx, time.Second)
				ready := nativeRoute.route.DurableReadyForOwner(readCtx, rt.db, project, p.Raw)
				stop()
				if !ready {
					state.ETH.ReceivingReady = false
				}
			}
			for m, epoch := range ordinaryEpochs {
				// A quote can finish after the source has revoked this
				// watch's evidence. A replacement generation cannot certify
				// the previous watch read, even if terms are unchanged.
				if rt.tokenEpoch(m) != epoch {
					states[m].ReceivingReady = false
				}
			}
			if delegatedNative {
				// Do not substitute a renewed proof lease for the one this
				// response started under, even if the route terms are unchanged.
				current := rt.delegated.routeState(project, p.Raw, false)
				state.ETH.IssuanceEnabled = state.ETH.IssuanceEnabled &&
					current.certifiedUntil.Equal(nativeRoute.certifiedUntil) &&
					current.observedAt.Before(nativeRoute.certifiedUntil)
				if !state.ETH.IssuanceEnabled || !current.allowed || current.route != nativeRoute.route {
					state.ETH.ReceivingReady = false
				}
			}
			// A sample can age out while another asset's quote or the
			// delegated proof read completes. Apply the issue-time policy
			// at one response boundary, not each request's finish time.
			at := rt.quoteNow()
			for m, v := range states {
				q := quotes[m]
				token, ok := ethrail.Lookup(m)
				v.QuoteReady = v.ReceivingReady && ok && q != nil && token.QuoteFresh(q.SourceVersion, q.ObservedAt, at)
			}
			return state, nil
		},
		Set: func(ctx context.Context, tx *sql.Tx, project, address string, optIn bool) error {
			err := rt.setProjectEthereum(ctx, tx, project, address, optIn)
			switch {
			case errors.Is(err, errEthereumRecipientInvalid):
				return owner.ErrEthereumAddressInvalid
			case errors.Is(err, errEthereumRecipientTaken):
				return owner.ErrEthereumAddressTaken
			case errors.Is(err, errEthereumCallbackNotReady):
				return owner.ErrEthereumNotReady
			default:
				return err
			}
		},
	}
}
