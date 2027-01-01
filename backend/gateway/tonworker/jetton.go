package tonworker

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/tonsource"
)

const nativeRail = "ton.gram"
const usdtRail = "usdt.ton"

// Optional only at the source boundary so old native fixtures and an
// unavailable USDT rail never alter native behavior.
type USDTSource interface {
	ResolveUSDTWallet(context.Context, tonsource.Address, tonsource.Boundary) (tonsource.JettonBinding, error)
	VerifyUSDTWallet(context.Context, tonsource.JettonBinding, tonsource.Boundary) (tonsource.JettonWalletProof, error)
}
type usdtGetterFailure struct{ cause error }

func (e *usdtGetterFailure) Error() string { return e.cause.Error() }
func (e *usdtGetterFailure) Unwrap() error { return e.cause }

type watchStream struct {
	raw, method, ownerRaw, masterRaw string
}
type jettonEvidence struct {
	ownerRaw, masterRaw, queryID, forwardTON string
	codeHash                                 []byte
	verifiedMC                               uint32
}

// EnableUSDTDiscovery must be applied before Run. Existing durable USDT
// watches do not rely on this issuance toggle to resume.
func (w *Worker) EnableUSDTDiscovery() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.source.(USDTSource); !ok {
		return errors.New("TON USDT source unavailable")
	}
	w.discoverUSDT = true
	return nil
}

// Only one bounded lookup for an unbound *current* owner at a time. Keep
// wallet-getter failure/backoff away from already qualified native readiness.
// No buyer or owner HTTP request calls provider lookup.
func (w *Worker) discoverStep(ctx context.Context) (err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	start := time.Now()
	if !w.discoverUSDT || start.Before(w.nextLookup) {
		return nil
	}
	// Discovery calls the same jetton getter as the financial scanner. A
	// getter hold must not consume an owner turn or issue a boundary read.
	if start.Before(w.retryAt) || start.Before(w.usdtRetryAt) {
		return nil
	}
	lastLookup := w.nextLookup
	w.nextLookup = start.Add(5 * time.Second)
	defer func() {
		if err == nil {
			return
		}
		var httpErr *tonsource.HTTPError
		if errors.As(err, &httpErr) && (httpErr.Status == 429 || httpErr.Status == 503) {
			wait := 40 * time.Second
			if httpErr.HasRetryAfter {
				wait = httpErr.RetryAfter
			}
			w.nextLookup = time.Now().Add(max(5*time.Second, wait))
		}
	}()
	var owner string
	err = w.db.QueryRowContext(ctx, `SELECT p.current_ton_owner_raw
	  FROM huetix_m0.projects p WHERE p.current_ton_owner_raw IS NOT NULL
	  AND NOT EXISTS(SELECT 1 FROM huetix_m0.ton_usdt_bindings j WHERE j.network='ton-mainnet' AND j.owner_raw=p.current_ton_owner_raw)
	  ORDER BY (p.current_ton_owner_raw <= $1),p.current_ton_owner_raw LIMIT 1`, w.afterLookup).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	w.afterLookup = owner
	addr, e := tonsource.ParseAddress(owner)
	if e != nil {
		return e
	}
	if w.sharedRetry != nil {
		allowed, gateErr := w.allowSharedProvider(ctx, time.Now())
		if gateErr != nil || !allowed {
			w.nextLookup = lastLookup
			return gateErr
		}
	}
	b, e := w.source.Boundary(ctx)
	if e != nil {
		// The financial scanner shares this boundary, not the wallet getter.
		if w.applySourceThrottle(e, time.Now()) {
			if storeErr := w.saveSharedRetry(ctx); storeErr != nil {
				return errors.Join(e, storeErr)
			}
		}
		return e
	}
	src := w.source.(USDTSource)
	res, e := src.ResolveUSDTWallet(ctx, addr, b)
	if e != nil {
		// Discovery and financial verification use the same v2 getter.
		// Honor a discovered throttle for USDT in both directions without
		// changing native history or persisting a provider-wide hold.
		w.applySourceThrottle(&usdtGetterFailure{cause: e}, time.Now())
		return e
	}
	if res.Owner != addr || res.Wallet.Raw() == "" || res.Wallet == addr || res.Master.Raw() == "" ||
		res.Profile != b.Profile || res.MCSeqno != b.MCSeqno || res.RootHash != b.RootHash {
		return tonsource.ErrWire
	}
	_, e = w.db.ExecContext(ctx, `INSERT INTO huetix_m0.ton_usdt_bindings(network,owner_raw,wallet_raw,master_raw,lookup_mc_seqno,lookup_root,source_profile)
	  VALUES('ton-mainnet',$1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, owner, res.Wallet.Raw(), res.Master.Raw(), res.MCSeqno, res.RootHash[:], res.Profile)
	if e != nil {
		return e
	}
	var agrees bool
	e = w.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM huetix_m0.ton_usdt_bindings
	   WHERE network='ton-mainnet' AND owner_raw=$1 AND wallet_raw=$2 AND master_raw=$3 AND source_profile=$4)`, owner, res.Wallet.Raw(), res.Master.Raw(), res.Profile).Scan(&agrees)
	if e != nil {
		return e
	}
	if !agrees {
		return tonsource.ErrHistoryConflict
	}
	w.boundUSDT[res.Wallet.Raw()] = res
	return nil
}

func (w *Worker) jettonBinding(ctx context.Context, stream watchStream, b tonsource.Boundary) (tonsource.JettonBinding, error) {
	var empty tonsource.JettonBinding
	src, ok := w.source.(USDTSource)
	if !ok {
		return empty, tonsource.ErrUnavailable
	}
	match := func(v tonsource.JettonBinding) bool {
		return v.Owner.Raw() == stream.ownerRaw && v.Wallet.Raw() == stream.raw && v.Master.Raw() == stream.masterRaw &&
			v.Profile == b.Profile && v.MCSeqno <= b.MCSeqno
	}
	if v, ok := w.boundUSDT[stream.raw]; ok {
		if !match(v) {
			return empty, tonsource.ErrHistoryConflict
		}
		return v, nil
	}
	// Restore a client-verified binding once per process instead of
	// manufacturing authority from SQL. Never replace the durable tuple
	// or its watcher on disagreement.
	owner, e := tonsource.ParseAddress(stream.ownerRaw)
	if e != nil {
		return empty, e
	}
	v, e := src.ResolveUSDTWallet(ctx, owner, b)
	if e != nil {
		return empty, &usdtGetterFailure{cause: e}
	}
	if !match(v) || v.MCSeqno != b.MCSeqno || v.RootHash != b.RootHash {
		return empty, tonsource.ErrHistoryConflict
	}
	w.boundUSDT[stream.raw] = v
	return v, nil
}

func (w *Worker) verifyJetton(ctx context.Context, stream watchStream, b tonsource.Boundary) (tonsource.JettonWalletProof, error) {
	var empty tonsource.JettonWalletProof
	v, e := w.jettonBinding(ctx, stream, b)
	if e != nil {
		return empty, e
	}
	if p, ok := w.jettonProofs[stream.raw]; ok && p.MCSeqno == b.MCSeqno && p.RootHash == b.RootHash && p.Binding == v {
		return p, nil
	}
	p, e := w.source.(USDTSource).VerifyUSDTWallet(ctx, v, b)
	if e != nil {
		return empty, &usdtGetterFailure{cause: e}
	}
	if p.Binding != v || p.MCSeqno != b.MCSeqno || p.RootHash != b.RootHash || (p.Deployed == (p.WalletCodeHash == [32]byte{})) {
		return empty, tonsource.ErrWire
	}
	w.jettonProofs[stream.raw] = p
	w.usdtThrottle = 0
	w.usdtRetryAt = time.Time{}
	return p, nil
}

func (w *Worker) jettonHeadReady(ctx context.Context, stream watchStream, b tonsource.Boundary, head tonsource.Transaction, exists bool) (bool, error) {
	if exists {
		if p, ok := w.jettonProofs[stream.raw]; ok && p.Deployed && p.MCSeqno <= b.MCSeqno &&
			p.Binding.Profile == b.Profile && p.Binding.Wallet.Raw() == stream.raw && p.Binding.Owner.Raw() == stream.ownerRaw && p.Binding.Master.Raw() == stream.masterRaw &&
			head.EndStatus == "active" && head.AfterCodeHash == p.WalletCodeHash {
			return true, nil
		}
	}
	p, e := w.verifyJetton(ctx, stream, b)
	if e != nil {
		return false, e
	}
	if !exists {
		// A certified undeployed official wallet can receive its first
		// real transfer. A deployed wallet with absent history is a gap.
		if p.Deployed || !p.Last.Empty() {
			return false, tonsource.ErrHistoryGap
		}
		return true, nil
	}
	if p.Last != head.Cursor {
		return false, tonsource.ErrHistoryGap
	}
	if !p.Deployed {
		// A legitimate TON-only prefund can give an undeployed jetton
		// account nonempty account history. The exact final state is
		// still authoritative; no activation by the project is required.
		return uninitializedJettonState(head.EndStatus, head.AfterCodeHash), nil
	}
	return head.EndStatus == "active" && head.AfterCodeHash == p.WalletCodeHash, nil
}

func uninitializedJettonState(status string, code [32]byte) bool {
	return (status == "nonexist" || status == "uninit") && code == [32]byte{}
}
