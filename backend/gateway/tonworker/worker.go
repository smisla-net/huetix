// Package tonworker commits complete finalized TON account history and then
// lets the shared ordinary settlement/outbox distinguish payable observations.
package tonworker

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/tonsource"
)

type Source interface {
	Boundary(context.Context) (tonsource.Boundary, error)
	Head(context.Context, tonsource.Address, tonsource.Boundary) (tonsource.Transaction, bool, error)
	Page(context.Context, tonsource.Address, tonsource.Boundary, tonsource.Cursor, tonsource.Cursor) (tonsource.Page, error)
	Exact(context.Context, tonsource.Address, tonsource.Boundary, tonsource.Cursor) (tonsource.Transaction, error)
}

type Worker struct {
	db                  *sql.DB
	nativeReceipt       *nativeReceiptHandoff
	source              Source
	mu                  sync.Mutex
	after               string
	retryAt             time.Time
	sharedRetry         *sharedRetryGate // nil for ordinary runtime and New
	consecutiveThrottle uint
	observedMu          sync.RWMutex
	observed            map[string]time.Time
	discoverUSDT        bool
	nextLookup          time.Time
	afterLookup         string
	boundUSDT           map[string]tonsource.JettonBinding
	jettonProofs        map[string]tonsource.JettonWalletProof
	usdtRetryAt         time.Time
	usdtThrottle        uint
}

func New(db *sql.DB, source Source) (*Worker, error) {
	if db == nil || source == nil {
		return nil, errors.New("TON worker configuration unavailable")
	}
	return &Worker{db: db, source: source, observed: map[string]time.Time{}, boundUSDT: map[string]tonsource.JettonBinding{}, jettonProofs: map[string]tonsource.JettonWalletProof{}}, nil
}

// Ready reports a successful qualified observation made by this process,
// never just a recent durable check from a previous runtime incarnation.
// It performs no external call and does not gate settlement or historical reads.
func (w *Worker) Ready(account string) bool {
	if w == nil || account == "" {
		return false
	}
	w.observedMu.RLock()
	defer w.observedMu.RUnlock()
	at := w.observed[account]
	return !at.IsZero() && time.Since(at) < time.Minute
}
func (w *Worker) markObserved(account string, ready bool) {
	w.observedMu.Lock()
	defer w.observedMu.Unlock()
	switch {
	case account == "":
		clear(w.observed)
	case ready:
		w.observed[account] = time.Now()
	default:
		delete(w.observed, account)
	}
}

func (w *Worker) Run(ctx context.Context) {
	var lastSharedRetryNotice time.Time
	for ctx.Err() == nil {
		step, cancel := context.WithTimeout(ctx, 12*time.Second)
		progressed, err := w.Step(step)
		cancel()
		discovery, stop := context.WithTimeout(ctx, 8*time.Second)
		discoveryErr := w.discoverStep(discovery)
		stop()
		if w.sharedRetry != nil && (lastSharedRetryNotice.IsZero() || time.Since(lastSharedRetryNotice) >= time.Minute) {
			switch {
			case errors.Is(err, errSharedRetryWriteUnknown) || errors.Is(discoveryErr, errSharedRetryWriteUnknown):
				slog.Warn("optional TON shared Retry-After write unconfirmed")
				lastSharedRetryNotice = time.Now()
			case errors.Is(err, errSharedRetryReadUnknown) || errors.Is(discoveryErr, errSharedRetryReadUnknown):
				slog.Warn("optional TON shared Retry-After authority unavailable")
				lastSharedRetryNotice = time.Now()
			}
		}
		delay := 5 * time.Second
		if progressed && err == nil {
			delay = 250 * time.Millisecond
		}
		w.mu.Lock()
		delay = max(delay, time.Until(w.retryAt))
		w.mu.Unlock()
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// A v2 jetton getter can be unavailable while the v3 history/finality
// surface is healthy. Hold only that rail for a getter-specific error; a
// shared source throttle still inhibits both TON rails.
// The result is true only for a shared-lane deadline learned from a valid
// Retry-After. It is independent of whether an optional store is attached.
func (w *Worker) applySourceThrottle(err error, at time.Time) bool {
	var httpErr *tonsource.HTTPError
	if !errors.As(err, &httpErr) || (httpErr.Status != 429 && httpErr.Status != 503) {
		return false
	}
	waitFor := func(attempt uint) time.Duration {
		if httpErr.HasRetryAfter {
			return max(5*time.Second, httpErr.RetryAfter)
		}
		return 40 * time.Second * (1 << (attempt - 1))
	}
	var getter *usdtGetterFailure
	if errors.As(err, &getter) {
		if w.usdtThrottle < 5 {
			w.usdtThrottle++
		}
		w.usdtRetryAt = at.Add(waitFor(w.usdtThrottle))
		for account := range w.boundUSDT {
			w.markObserved(account, false)
		}
		return false
	}
	if w.consecutiveThrottle < 5 {
		w.consecutiveThrottle++
	}
	w.retryAt = at.Add(waitFor(w.consecutiveThrottle))
	w.markObserved("", false)
	return httpErr.HasRetryAfter
}

// Step handles one account in bounded round-robin order, never reads the
// provider from an owner/buyer request, and leaves failed ranges pending.
func (w *Worker) Step(ctx context.Context) (advanced bool, result error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	started := time.Now()
	if started.Before(w.retryAt) {
		return false, tonsource.ErrUnavailable
	}
	var raw string
	var authorityRefused bool
	defer func() {
		if authorityRefused {
			return // refusal is not a provider observation or a durable watch failure
		}
		if result == nil {
			w.consecutiveThrottle = 0
			w.retryAt = time.Time{}
			return
		}
		w.markObserved(raw, false)
		if w.applySourceThrottle(result, time.Now()) {
			if err := w.saveSharedRetry(ctx); err != nil {
				result = errors.Join(result, err)
			}
		}
		if raw != "" && !errors.Is(result, context.Canceled) {
			notice, done := context.WithTimeout(context.WithoutCancel(ctx), 750*time.Millisecond)
			defer done()
			_ = w.noteFailure(notice, raw, started, result)
		}
	}()
	_, canWatchUSDT := w.source.(USDTSource)
	var stream watchStream
	err := w.db.QueryRowContext(ctx, `SELECT s.account_raw,s.method,s.owner_raw,s.master_raw FROM (
	  SELECT o.owner_raw AS account_raw,'ton.gram' AS method,o.owner_raw,'' AS master_raw FROM huetix_m0.ton_owners o
	  UNION ALL
	  SELECT j.wallet_raw,'usdt.ton',j.owner_raw,j.master_raw FROM huetix_m0.ton_usdt_bindings j
	      WHERE $2 AND j.network='ton-mainnet'
	) s LEFT JOIN huetix_m0.ton_watch w ON w.account_raw=s.account_raw AND w.network='ton-mainnet'
	WHERE NOT coalesce(w.incident,false) AND (w.method IS NULL OR w.method=s.method)
	ORDER BY (s.account_raw <= $1),s.account_raw,s.method LIMIT 1`, w.after, canWatchUSDT && !started.Before(w.usdtRetryAt)).
		Scan(&stream.raw, &stream.method, &stream.ownerRaw, &stream.masterRaw)
	raw = stream.raw
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	w.after = raw
	acct, err := tonsource.ParseAddress(raw)
	if err != nil {
		return false, err
	}
	if w.sharedRetry != nil {
		allowed, gateErr := w.allowSharedProvider(ctx, time.Now())
		if gateErr != nil || !allowed {
			authorityRefused = true
			if gateErr != nil {
				return false, gateErr
			}
			return false, tonsource.ErrUnavailable
		}
	}
	b, err := w.source.Boundary(ctx)
	if err != nil {
		w.markObserved("", false)
		return false, err
	}
	current, err := w.read(ctx, raw)
	if err != nil {
		return false, err
	}
	if current.exists && (b.Profile != current.profile || b.MCSeqno < current.mc) {
		return false, tonsource.ErrStale
	}
	// A saved backfill can complete an exact historical interval without
	// observing the current account head again. That may release settlement,
	// but it is not a fresh receiving-eligibility observation.
	checkedHead := false
	openedHere := false
	if !current.running {
		head, ok, err := w.source.Head(ctx, acct, b)
		if err != nil {
			return false, err
		}
		if !ok && !current.last.Empty() {
			return false, tonsource.ErrHistoryGap
		}
		var cert []byte
		if ok {
			if head.Account != acct || head.Cursor.Empty() {
				return false, tonsource.ErrWire
			}
			cert, _, e := fingerprint(head)
			if e != nil {
				return false, e
			}
			currentTip := head.Cursor
			eligible := head.SupportsOwnerAfterState()
			if stream.method == usdtRail {
				eligible, e = w.jettonHeadReady(ctx, stream, b, head, true)
				if e != nil {
					return false, e
				}
			}
			if current.exists && !current.last.Empty() {
				if currentTip.LT < current.last.LT {
					return false, tonsource.ErrHistoryGap
				}
				if currentTip.LT == current.last.LT {
					if currentTip.Hash != current.last.Hash || !equal(cert, current.cert) {
						return false, w.hold(ctx, raw, current, head, "saved_head_changed")
					}
					applied, e := w.refresh(ctx, raw, current, b, eligible)
					if e == nil && applied {
						w.markObserved(raw, eligible)
					}
					return false, e
				}
			}
			if !current.exists {
				e = w.bootstrap(ctx, stream, b, currentTip, cert, eligible)
				if e == nil {
					w.markObserved(raw, eligible)
				}
				return e == nil, e
			}
			previous := current.last
			opened, err := w.begin(ctx, raw, current, b, currentTip, cert, eligible)
			if err != nil {
				return false, err
			}
			current, err = w.read(ctx, raw)
			if err != nil {
				return false, err
			}
			if !current.running {
				return false, nil
			}
			checkedHead = current.head == currentTip && current.pinMC == b.MCSeqno &&
				current.pinTime.Equal(b.Time) && equal(current.headCert, cert) &&
				current.receiveReady == eligible
			// Only a newly committed range can supply a receipt for this Step.
			openedHere = w.nativeReceipt != nil && opened && checkedHead && current.last == previous
		} else {
			// Empty history is not an assertion about deployed code. Ask
			// for explicit account state at the same authoritative boundary.
			var canReceive bool
			if stream.method == usdtRail {
				canReceive, err = w.jettonHeadReady(ctx, stream, b, tonsource.Transaction{}, false)
				if err != nil {
					return false, err
				}
			} else if genesis, ok := w.source.(interface {
				VerifyUninitialized(context.Context, tonsource.Address, tonsource.Boundary) (bool, error)
			}); ok {
				canReceive, err = genesis.VerifyUninitialized(ctx, acct, b)
				if err != nil {
					return false, err
				}
			}
			if !current.exists {
				e := w.bootstrap(ctx, stream, b, tonsource.Cursor{}, cert, canReceive)
				if e == nil {
					w.markObserved(raw, canReceive)
				}
				return e == nil, e
			}
			applied, e := w.refresh(ctx, raw, current, b, canReceive)
			if e == nil && applied {
				w.markObserved(raw, canReceive)
			}
			return false, e
		}
	}
	if b.MCSeqno < current.pinMC {
		return false, tonsource.ErrStale
	}
	page, receiptWitness, err := w.readReleasePage(ctx, acct, b, stream.method, current, openedHere)
	if err != nil {
		return false, w.checkSavedStopConflict(ctx, raw, acct, b, current, err)
	}
	if page.Reached != (page.Next == current.last) || !page.Reached && (page.Next.Empty() || page.Next.LT >= current.next.LT) || len(page.Transactions) > 1000 {
		return false, tonsource.ErrHistoryGap
	}
	if len(page.Transactions) == 0 {
		return false, tonsource.ErrHistoryGap
	}
	if page.Transactions[len(page.Transactions)-1].Cursor != current.next {
		return false, tonsource.ErrHistoryGap
	}
	if page.Transactions[0].Prev != page.Next {
		return false, tonsource.ErrHistoryGap
	}
	var savedStop *tonsource.Transaction
	if page.Reached && !current.last.Empty() {
		// Prev links prove identity, not immutable decoding evidence. Recheck
		// the previously completed stop transaction before releasing staged
		// later events (including after a restart with backfill in progress).
		stop, e := w.source.Exact(ctx, acct, b, current.last)
		if e != nil {
			return false, w.checkSavedStopConflict(ctx, raw, acct, b, current, e)
		}
		if stop.Account != acct || stop.Cursor != current.last || stop.MCSeqno > current.mc {
			return false, tonsource.ErrHistoryConflict
		}
		cert, _, e := fingerprint(stop)
		if e != nil {
			return false, e
		}
		if !equal(cert, current.cert) {
			return false, w.hold(ctx, raw, current, stop, "saved_stop_evidence_changed")
		}
		savedStop = &stop
	}
	var jettonProof tonsource.JettonWalletProof
	if stream.method == usdtRail {
		jettonProof, err = w.verifyJetton(ctx, stream, b)
		if err != nil {
			return false, err
		}
	}
	items := make([]observation, 0, len(page.Transactions))
	for i, item := range page.Transactions {
		if item.Account != acct || item.Profile != b.Profile || item.MCSeqno > current.pinMC || time.Unix(int64(item.UnixTime), 0).After(current.pinTime) || item.Cursor.LT <= current.last.LT ||
			i > 0 && item.Prev != page.Transactions[i-1].Cursor {
			return false, tonsource.ErrHistoryGap
		}
		cert, verifiedRoot, e := fingerprint(item)
		if e != nil {
			return false, e
		}
		if item.Cursor == current.head && !equal(cert, current.headCert) {
			return false, w.hold(ctx, raw, current, item, "pinned_head_changed")
		}
		if stream.method == usdtRail {
			if !jettonProof.Deployed {
				if !uninitializedJettonState(item.OrigStatus, item.BeforeCodeHash) || !uninitializedJettonState(item.EndStatus, item.AfterCodeHash) {
					return false, tonsource.ErrHistoryGap
				}
				items = append(items, observation{transaction: item, review: "jetton_wallet_not_deployed", decoder: tonsource.USDTDecoderVersion, method: usdtRail, cert: cert,
					jetton: &jettonEvidence{ownerRaw: stream.ownerRaw, masterRaw: stream.masterRaw, verifiedMC: jettonProof.MCSeqno}})
				continue
			}
			obs, e := tonsource.DecodeUSDT(item, jettonProof)
			if errors.Is(e, tonsource.ErrUSDTBeforeCode) {
				previous, prevErr := w.bridgePredecessor(ctx, acct, b, page, savedStop, i)
				if prevErr != nil {
					return false, prevErr
				}
				obs, e = tonsource.DecodeUSDTSelfReceipt(item, previous, jettonProof)
			}
			if e != nil {
				return false, e
			}
			if obs.Eligible() && (verifiedRoot == [32]byte{} || verifiedRoot != obs.BodyRoot) {
				return false, tonsource.ErrWire
			}
			mode := ""
			review := obs.Review
			if obs.Eligible() {
				mode = "jetton_internal_transfer"
			} else if review == "" {
				review = "not_usdt_payment"
			}
			j := &jettonEvidence{ownerRaw: stream.ownerRaw, masterRaw: stream.masterRaw,
				codeHash: jettonProof.WalletCodeHash[:], verifiedMC: jettonProof.MCSeqno}
			if obs.Eligible() {
				j.queryID = strconv.FormatUint(obs.QueryID, 10)
				j.forwardTON = obs.ForwardTONRaw
			}
			items = append(items, observation{transaction: item, rawAmount: obs.RawAmount, memo: obs.Memo, mode: mode,
				review: review, decoder: tonsource.USDTDecoderVersion, method: usdtRail, cert: cert, jetton: j})
			continue
		}
		obs, e := tonsource.DecodeNative(item, acct, item.SupportsNativeWallet())
		if errors.Is(e, tonsource.ErrNativeBeforeCode) {
			previous, prevErr := w.bridgePredecessor(ctx, acct, b, page, savedStop, i)
			if prevErr != nil {
				return false, prevErr
			}
			decodeCopy, recoverErr := tonsource.RecoverNativeBeforeCode(item, previous)
			if recoverErr != nil {
				return false, recoverErr
			}
			obs, e = tonsource.DecodeNative(decodeCopy, acct, decodeCopy.SupportsNativeWallet())
		}
		if e != nil {
			return false, e
		}
		if obs.Eligible() && (verifiedRoot == [32]byte{} || verifiedRoot != obs.BodyRoot) {
			return false, tonsource.ErrWire
		}
		items = append(items, observation{transaction: item, rawAmount: obs.RawAmount, memo: obs.Memo, mode: obs.Mode,
			review: obs.Review, decoder: tonsource.NativeDecoderVersion, method: nativeRail, cert: cert})
	}
	applied, e := w.commitPage(ctx, raw, current, page, items, checkedHead)
	if e == nil && applied && page.Reached {
		w.markObserved(raw, checkedHead && current.receiveReady)
	}
	if w.nativeReceipt != nil && openedHere && e == nil && applied && page.Reached && len(items) == 1 && items[0].method == nativeRail && items[0].review == "missing_memo" {
		w.nativeReceipt.offer(receiptWitness)
	}
	return e == nil, e
}

// bridgePredecessor reads no extra history when the exact predecessor was
// already verified in this page, or was the saved stop immediately before it.
func (w *Worker) bridgePredecessor(ctx context.Context, account tonsource.Address, b tonsource.Boundary, page tonsource.Page, savedStop *tonsource.Transaction, i int) (tonsource.Transaction, error) {
	switch {
	case i > 0:
		return page.Transactions[i-1], nil
	case savedStop != nil:
		return *savedStop, nil
	case page.Transactions[i].Prev.Empty():
		return tonsource.Transaction{}, tonsource.ErrHistoryGap
	default:
		return w.source.Exact(ctx, account, b, page.Transactions[i].Prev)
	}
}

// A provider transport gap, a pruned historic row, or a generic
// malformed answer cannot create a durable money-side incident. Only exact
// positive alternative evidence at this watch's saved anchor can do so.
func (w *Worker) checkSavedStopConflict(ctx context.Context, raw string, a tonsource.Address, b tonsource.Boundary, p progress, err error) error {
	item, confirmed := positiveStopConflict(err, a, b, p.last)
	if !confirmed {
		return err
	}
	return w.hold(ctx, raw, p, item, "saved_stop_hash_changed", p.last)
}

func positiveStopConflict(err error, a tonsource.Address, b tonsource.Boundary, saved tonsource.Cursor) (tonsource.Transaction, bool) {
	var c *tonsource.SavedCursorConflict
	if !errors.As(err, &c) || c == nil || saved.Empty() || c.Expected != saved || c.Actual.Empty() ||
		c.Actual.LT != saved.LT || c.Actual.Hash == saved.Hash || c.Actual.Hash == [32]byte{} ||
		c.Observed.Account != a || c.Observed.Profile != b.Profile || c.Observed.MCSeqno == 0 || c.Observed.MCSeqno > b.MCSeqno {
		return tonsource.Transaction{}, false
	}
	if c.ViaPredecessor {
		if c.Observed.Prev != c.Actual || c.Observed.Cursor.LT <= saved.LT {
			return tonsource.Transaction{}, false
		}
	} else if c.Observed.Cursor != c.Actual {
		return tonsource.Transaction{}, false
	}
	return c.Observed, true
}

type observation struct {
	transaction                              tonsource.Transaction
	rawAmount, mode, review, decoder, method string
	memo, cert                               []byte
	jetton                                   *jettonEvidence
}
type progress struct {
	exists, running  bool
	last, head, next tonsource.Cursor
	cert, headCert   []byte
	mc, pinMC        uint32
	pinTime          time.Time
	receiveReady     bool
	profile          string
}

func equal(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
func textLT(c tonsource.Cursor) string { return strconv.FormatUint(c.LT, 10) }
func hashBytes(c tonsource.Cursor) []byte {
	if c.Empty() {
		return nil
	}
	return c.Hash[:]
}
func cursor(lt string, hash []byte) (tonsource.Cursor, error) {
	n, e := strconv.ParseUint(lt, 10, 64)
	if e != nil || n == 0 && len(hash) != 0 || n > 0 && len(hash) != 32 {
		return tonsource.Cursor{}, tonsource.ErrHistoryConflict
	}
	var c tonsource.Cursor
	c.LT = n
	copy(c.Hash[:], hash)
	if c.LT != 0 && c.Hash == [32]byte{} {
		return tonsource.Cursor{}, tonsource.ErrHistoryConflict
	}
	return c, nil
}

// Fingerprint canonical typed financially relevant evidence, not mutable
// provider display/enrichment fields or base64 spelling of the same hash.
func fingerprint(tx tonsource.Transaction) ([]byte, [32]byte, error) {
	bodyRoot, e := tonsource.CanonicalNativeBodyHash(tx)
	if e != nil {
		return nil, bodyRoot, e
	}
	type msg struct {
		Hash, BodyHash, BodyTransportDigest [32]byte
		Source, Destination, Value          string
		Bounce, Bounced                     *bool
	}
	var m *msg
	if v := tx.Inbound; v != nil {
		var wire [32]byte
		if bodyRoot == [32]byte{} && v.Body != "" {
			wire = sha256.Sum256([]byte(v.Body))
		}
		m = &msg{v.Hash, bodyRoot, wire, v.Source, v.Destination.Raw(), v.Value, v.Bounce, v.Bounced}
	}
	facts := struct {
		Account                       string
		Cursor, Prev                  tonsource.Cursor
		UnixTime, MCSeqno             uint32
		Block                         tonsource.BlockRef
		OrigStatus, EndStatus         string
		Inbound                       *msg
		Description                   tonsource.Description
		Outgoing                      int
		BeforeCodeHash, AfterCodeHash [32]byte
	}{tx.Account.Raw(), tx.Cursor, tx.Prev, tx.UnixTime, tx.MCSeqno, tx.Block, tx.OrigStatus, tx.EndStatus, m, tx.Description, tx.Outgoing, tx.BeforeCodeHash, tx.AfterCodeHash}
	raw, e := json.Marshal(facts)
	if e != nil {
		return nil, bodyRoot, e
	}
	sum := sha256.Sum256(raw)
	return sum[:], bodyRoot, nil
}
