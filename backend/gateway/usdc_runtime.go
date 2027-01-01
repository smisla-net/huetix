package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bscassetquote"
	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/orderhttp"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

// A bounded USDC-only catch-up window for the mounted runtime. The stock
// scanner still shrinks this on provider limits and verifies every range.
const usdcRuntimeMaxBlocks uint64 = 128

type USDCRuntimeConfig struct {
	Schema, Issuance, Preview, PreviewDebt, AttemptSample bool
	SourceFile, ReceiverFile                              string
	sourceSnapshot                                        *usdcSourceSnapshot
	Recovery                                              USDCRecoveryProfile
}

type usdcSourceSnapshot struct {
	file string
	read func() (string, error)
}

func (cfg USDCRuntimeConfig) sourceEndpoint() (string, error) {
	if snapshot := cfg.sourceSnapshot; snapshot != nil {
		if snapshot.file != cfg.SourceFile {
			return "", errors.New("USDC source file selection changed")
		}
		return snapshot.read()
	}
	return readRPCConfigFile(cfg.SourceFile)
}

// GuardBSCUSDTReserveForUSDC declines the optional USDT reserve when it is
// also the configured USDC source. Distinct URLs do not prove independent
// upstreams or quotas. Snapshot the one USDC read for ConfigureUSDC to use;
// checking one file value and then reopening it could admit a shared source.
func GuardBSCUSDTReserveForUSDC(rpc RPCConfig, usdc USDCRuntimeConfig) (RPCConfig, USDCRuntimeConfig, error) {
	if rpc.reserve == "" || !usdc.Schema || usdc.SourceFile == "" {
		return rpc, usdc, nil
	}
	endpoint, err := usdc.sourceEndpoint()
	usdc.sourceSnapshot = &usdcSourceSnapshot{file: usdc.SourceFile, read: func() (string, error) {
		return endpoint, err
	}}
	if err != nil || !sameBSCUSDTReserveUSDCWireEndpoint(rpc.reserve, endpoint) {
		return rpc, usdc, nil
	}
	// Use the same constructor validation as both rails. It does not dial.
	for _, raw := range []string{rpc.reserve, endpoint} {
		source, err := scanner.NewHTTP(raw, 8192)
		if err != nil {
			return rpc, usdc, nil
		}
		source.Close()
	}
	rpc.reserve = ""
	rpc.reserveHistoryMaxAge = 0
	rpc.reserveInvalid = true
	return rpc, usdc, errors.New("optional BSC USDT reserve refused: endpoint shared with BSC USDC")
}

// A query can affect routing or quota selection at a provider. Require the
// same valid wire query instead of decoding/re-encoding it in the existing
// primary/reserve alias check, which has a different compatibility contract.
func sameBSCUSDTReserveUSDCWireEndpoint(reserve, usdc string) bool {
	a, err := url.Parse(reserve)
	if err != nil || a.Opaque != "" {
		return false
	}
	b, err := url.Parse(usdc)
	if err != nil || b.Opaque != "" || a.RawQuery != b.RawQuery || a.ForceQuery != b.ForceQuery {
		return false
	}
	if _, err := url.ParseQuery(a.RawQuery); err != nil {
		return false
	}
	return sameConfiguredRPC(reserve, usdc)
}

// USDCRuntimeMigrations appends the two USDC steps to the frozen base
// migrations when the USDC schema is enabled.
func USDCRuntimeMigrations(schema bool) []database.Step {
	if !schema {
		return Migrations()
	}
	return append(Migrations(), USDCMigration(), USDCIssuanceMigration())
}

// ParseUSDCRuntime keeps storage compatibility independent of issuing new
// invoices. Keep Schema on after migration even if Issuance is shut off.
func ParseUSDCRuntime(schema, issuance, sourceFile string) (USDCRuntimeConfig, error) {
	if (schema != "" && schema != "0" && schema != "1") || (issuance != "" && issuance != "0" && issuance != "1") ||
		(schema != "1" && (issuance == "1" || sourceFile != "")) {
		return USDCRuntimeConfig{}, errors.New("invalid simple M0 USDC profile")
	}
	return USDCRuntimeConfig{Schema: schema == "1", Issuance: issuance == "1", SourceFile: sourceFile}, nil
}

type usdcRuntime struct {
	db            *sql.DB
	source        *scanner.HTTP
	attemptSample *scanner.USDCAttemptSample
	observation   *USDCObservationWorker
	preview       *scanner.ConfirmationLane
	previewDebt   bool
	quote         func(context.Context) (usdcstore.Quote, error)
	workspace     *bscsettings.Store
	approvals     usdcReceiverApprovals
	fence         *usdcstore.SettlementFence
}

func currentUSDCQuote(ctx context.Context) (usdcstore.Quote, error) {
	q, err := bscassetquote.Fetch(ctx, usdcstore.Method)
	if err != nil || q.Method != usdcstore.Method {
		return usdcstore.Quote{}, errors.New("BSC USDC quote unavailable")
	}
	return usdcstore.Quote{RateUSDPerUSDC: q.RateUSDPerAsset, SourceVersion: q.SourceVersion, ObservedAt: q.ObservedAt}, nil
}

// ConfigureUSDC keeps the legacy app usable even with no qualified optional
// source. Existing USDC reads and staged settlement survive issuance-off.
func (w *Workers) ConfigureUSDC(cfg USDCRuntimeConfig) error {
	if w == nil || w.db == nil || w.usdc != nil {
		return errors.New("invalid USDC runtime setup")
	}
	if !cfg.Schema {
		return nil
	}
	approvals, proofErr := readUSDCReceiverApprovals(cfg.ReceiverFile)
	w.usdc = &usdcRuntime{db: w.db, approvals: approvals, fence: usdcstore.NewSettlementFence(), previewDebt: cfg.PreviewDebt}
	if cfg.SourceFile == "" {
		if cfg.Issuance {
			return errors.New("USDC issuance requires the mounted source file")
		}
		return nil
	}
	endpoint, err := cfg.sourceEndpoint()
	if err != nil {
		return errors.New("USDC source file unavailable")
	}
	source, err := scanner.NewHTTP(endpoint, 8192)
	if err != nil {
		return errors.New("USDC source unavailable")
	}
	recovery, err := cfg.recoveryPair(endpoint, source)
	if err != nil {
		source.Close()
		return err
	}
	if err := w.configureUSDCSource(source, cfg.Issuance && len(approvals) > 0, currentUSDCQuote); err != nil {
		if recovery != nil {
			recovery.Close()
		}
		return err
	}
	w.usdc.observation.recovery = recovery
	if cfg.AttemptSample {
		w.usdc.attemptSample = source.EnableUSDCAttemptSample()
	}
	if cfg.Preview {
		w.usdc.enablePreview()
	}
	if proofErr != nil || (cfg.Issuance && len(approvals) == 0) {
		return errors.New("USDC receiver qualification unavailable")
	}
	return nil
}

func (w *Workers) configureUSDCSource(source *scanner.HTTP, issue bool, quote func(context.Context) (usdcstore.Quote, error)) error {
	limit := usdcRuntimeMaxBlocks
	if w.usdc.workspace != nil {
		limit = workspaceBSCLogBlocks
	}
	obs, err := NewUSDCObservationWorker(w.db, source, USDCObservationConfig{Enabled: true, MaxBlocks: limit})
	if err != nil {
		source.Close()
		return err
	}
	if w.usdc.workspace != nil {
		obs.scan.EnableWorkspaceUSDCRangeGrowth()
	}
	w.usdc.source, w.usdc.observation, w.usdc.fence = source, obs, obs.store.Fence
	if issue {
		w.usdc.quote = quote
	}
	return nil
}

func (r *usdcRuntime) ready(ctx context.Context, address string) (bool, error) {
	if r.observation == nil || address == scanner.USDT || address == scanner.USDC || r.fence.Blocked(address) {
		return false, nil
	}
	ready, err := r.observation.Ready(ctx, address)
	if err != nil || !ready {
		return false, err
	}
	var project, destination, key string
	err = r.db.QueryRowContext(ctx, `SELECT p.id,v.destination,v.signing_key FROM huetix_m0.projects p
	   JOIN huetix_m0.callback_versions v ON (v.project_id,v.version)=(p.id,p.callback_version)
	   WHERE p.current_address=$1 AND v.bsc_usdc_profile=$2`, address, usdcstore.CallbackProfile).Scan(&project, &destination, &key)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if r.workspace != nil {
		return r.workspace.USDCEnabled(ctx, project)
	}
	return r.approvals.admits(project, destination, key), nil
}

// openReadiness pins this process's current issuance generation and checks
// the exact project/address/callback before external pricing. At allocation
// time only the in-process lease and the already locked database tuple are
// used. A recovery in a new generation never revives an in-flight quote.
func (r *usdcRuntime) openReadiness(ctx context.Context, target usdcstore.IssueTarget) (usdcstore.IssueLease, error) {
	w := r.observation
	if w == nil || r.fence == nil || !usdcReadyAddress.MatchString(target.Recipient) || target.Recipient == scanner.USDT ||
		target.Recipient == scanner.USDC || target.CallbackVersion <= 0 || r.fence.Blocked(target.Recipient) {
		return nil, nil
	}
	p, generation, ok := w.readIssueProof(target.Recipient)
	if !ok {
		return nil, nil
	}
	h := p.checkpoint
	var destination, key string
	err := r.db.QueryRowContext(ctx, `SELECT c.destination,c.signing_key
	  FROM huetix_m0.usdc_scan_cursors w
	  JOIN huetix_m0.projects p ON (p.id,p.current_address)=(w.project_id,w.recipient)
	  JOIN huetix_m0.callback_versions c ON (c.project_id,c.version)=(p.id,p.callback_version)
	  WHERE (w.project_id,w.recipient,c.version)=($1,$2,$3) AND w.checked AND NOT w.incident AND c.bsc_usdc_profile=$4
	    AND (w.height,w.block_hash,w.block_time)=($5,$6,$7)`,
		target.ProjectID, target.Recipient, target.CallbackVersion, usdcstore.CallbackProfile, h.Height, h.Hash, h.Time).Scan(&destination, &key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if r.workspace != nil {
		enabled, e := r.workspace.USDCEnabled(ctx, target.ProjectID)
		if e != nil || !enabled {
			return nil, e
		}
	} else if !r.approvals.admits(target.ProjectID, destination, key) {
		return nil, nil
	}
	current, g, healthy := w.readIssueProof(target.Recipient)
	if !healthy || g != generation || current.checkpoint != h || r.fence.Blocked(target.Recipient) {
		return nil, nil
	}
	return func(b usdcstore.IssueBoundary) func() {
		if b.IssueTarget != target || b.Destination != destination || b.Key != key ||
			r.workspace == nil && !r.approvals.admits(target.ProjectID, b.Destination, b.Key) {
			return nil
		}
		// The allocator already holds its SQL scope. Only the bounded Commit
		// can run while the pending-conflict and source leases are held.
		// Publishers do not take readyMu while holding the conflict fence.
		releaseScope, allowed := r.fence.AcquireIssueScope(target.Recipient)
		if !allowed || releaseScope == nil {
			return nil
		}
		// Routine advancement can renew and advance this watch in the same
		// generation. Compare the newest proof to the actual locked row.
		releaseProof := w.holdIssueProof(target.Recipient, generation, scanner.Header{
			Height: b.Height, Hash: b.BlockHash, Time: b.BlockTime,
		})
		if releaseProof == nil {
			releaseScope()
			return nil
		}
		return func() {
			releaseProof()
			releaseScope()
		}
	}, nil
}

func (r *usdcRuntime) anchor(ctx context.Context) (scanner.Header, error) {
	if r.source == nil || r.observation != nil && r.observation.recovery != nil {
		return scanner.Header{}, scanner.ErrUnavailable
	}
	defer r.source.USDCFinancialScope()()
	head, err := r.source.Finalized(ctx)
	if err != nil {
		return scanner.Header{}, err
	}
	at := time.Unix(int64(head.Time), 0)
	if head.Height == 0 || time.Since(at) > time.Minute || time.Until(at) > 10*time.Second {
		return scanner.Header{}, scanner.ErrUnavailable
	}
	numeric, err := r.source.Header(ctx, head.Height)
	if err != nil {
		return scanner.Header{}, err
	}
	if numeric != head {
		return scanner.Header{}, scanner.ErrAdmissionContradiction
	}
	return head, nil
}

func (r *usdcRuntime) dispatch(checkout string) *orderhttp.USDCDispatch {
	if r == nil {
		return nil
	}
	return &orderhttp.USDCDispatch{Issuer: usdcstore.Issuer{DB: r.db, CheckoutOrigin: checkout, OpenReadiness: r.openReadiness, Quote: r.quote},
		Reader: usdcstore.RuntimeReader{DB: r.db}, BuyerConfirming: r.buyerConfirming}
}

func (r *usdcRuntime) observe(ctx context.Context) {
	if r.observation == nil {
		return
	}
	defer r.source.Close()
	if recovery := r.observation.recovery; recovery != nil {
		defer recovery.Close()
	}
	if r.attemptSample != nil {
		cancel := r.attemptSample.Start(ctx, func(report scanner.USDCAttemptReport) {
			b, err := json.Marshal(report)
			if err == nil {
				slog.Info("BSC USDC request sample", "report", string(b))
			}
		})
		defer cancel()
	}
	if r.preview != nil {
		previewCtx, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); r.runPreview(previewCtx) }()
		defer func() { stop(); <-done }()
	}
	var attempt uint
	var reports usdcObservationLog
	for ctx.Err() == nil {
		pass, cancel := context.WithTimeout(ctx, 20*time.Second)
		advanced, caughtUp, err := r.observation.stepForSchedule(pass)
		cancel()
		delay, nextAttempt := r.observationDelay(advanced, caughtUp, err, attempt)
		if recovery := r.observation.recovery; recovery != nil && err != nil {
			// The selector already quarantines a throttled lane; never make
			// the independent candidate wait out the primary's Retry-After.
			s := recovery.Status()
			switch {
			case s.RecoveryState == "switching":
				delay = 250 * time.Millisecond
			case !s.RetryAt.IsZero():
				delay = max(250*time.Millisecond, time.Until(s.RetryAt))
			}
		}
		if r.workspace != nil && ctx.Err() == nil {
			reports.emit(time.Now(), slog.Default(), advanced, err, delay)
		}
		attempt = nextAttempt
		if !usdcSleep(ctx, delay) {
			return
		}
	}
}

// Scope telemetry only selects sleep after a successful advance. Idle, failure
// and provider retry timing are unchanged; this is not a readiness input.
func (r *usdcRuntime) observationDelay(advanced, caughtUp bool, err error, attempt uint) (time.Duration, uint) {
	if r.workspace != nil && err == nil && advanced && caughtUp {
		return scanner.WorkspaceTokenPoll, 0
	}
	const poll = 2 * time.Second
	if err == nil {
		if advanced && !caughtUp {
			return 250 * time.Millisecond, 0
		}
		return poll, 0
	}
	if d, ok := scanner.EndpointRetryDelay(err, attempt+1); ok {
		return max(poll, d), min(attempt+1, 8)
	}
	return 5 * time.Second, attempt
}

func (r *usdcRuntime) settle(ctx context.Context) {
	consumer := usdcstore.Consumer{DB: r.db, Fence: r.fence}
	after := ""
	var nextCold time.Time
	for ctx.Err() == nil {
		batch, cancel := context.WithTimeout(ctx, 8*time.Second)
		probes := 4 // no cold replay fan-out across the full pending queue
		if time.Now().Before(nextCold) {
			probes = 0
		}
		next, until, err := r.settleBatch(batch, consumer, after, probes)
		after = next
		if !until.IsZero() {
			nextCold = until
		}
		cancel()
		delay := time.Second
		if err != nil && ctx.Err() == nil {
			slog.Warn("BSC USDC settlement unavailable")
			delay = 5 * time.Second
		}
		if !usdcSleep(ctx, delay) {
			return
		}
	}
}

// settleBatch rotates only the cold work that consumed a source probe. A
// skipped cold key must remain due, while warm keys can settle under cooldown.
func (r *usdcRuntime) settleBatch(ctx context.Context, consumer usdcstore.Consumer, after string, probes int) (string, time.Time, error) {
	keys, err := r.pending(ctx, after)
	if err != nil {
		return after, time.Time{}, err
	}
	var nextCold time.Time
	for _, p := range keys {
		before := probes
		admission, e := r.admitPending(ctx, p.key, &probes)
		if probes < before {
			after = p.recipient
		}
		if e != nil {
			if d, throttled := scanner.EndpointRetryDelay(e, 1); throttled {
				// A paired observer owns both cooldowns in Failover.
				// RejectCold has invalidated this generation; carrying
				// its Retry-After into the next lane would freeze B.
				if r.observation == nil || r.observation.recovery == nil {
					nextCold, probes = time.Now().Add(max(2*time.Second, d)), 0
				}
			}
			continue // unavailable cold evidence never grants permission
		}
		_, e = consumer.Process(admission.ctx, p.key)
		admission.release()
		if e != nil {
			if !errors.Is(e, usdcstore.ErrSettlementUnverified) {
				err = e // one pending recipient cannot block a sibling
			}
		} else {
			r.fence.Forget(p.key)
		}
	}
	return after, nextCold, err
}

type usdcPending struct {
	key       settlement.Key
	recipient string
}

func (r *usdcRuntime) pending(ctx context.Context, after string) ([]usdcPending, error) {
	rows, err := r.db.QueryContext(ctx, `WITH due AS (
	   SELECT u.chain_id,u.tx_hash,u.ordinal,u.recipient,
	    row_number() OVER(PARTITION BY u.recipient ORDER BY u.block_height,u.tx_index,u.ordinal,u.tx_hash) AS scope_rank
	   FROM huetix_m0.usdc_inbox u JOIN huetix_m0.usdc_scan_cursors w USING(project_id,recipient)
	  WHERE u.contract=$1 AND NOT u.incident AND NOT w.incident
	  AND NOT (u.recipient=ANY(coalesce($2::text[],'{}')))
	  AND NOT EXISTS(SELECT FROM huetix_m0.settlement_results o JOIN huetix_m0.inbox i USING(chain_id,tx_hash,ordinal)
	    WHERE (o.chain_id,o.tx_hash,o.ordinal)=(u.chain_id,u.tx_hash,u.ordinal) AND i.contract=$1)
	  ) SELECT chain_id,tx_hash,ordinal,recipient FROM due
	  ORDER BY scope_rank,(recipient<=$3),recipient LIMIT 32`, usdcstore.Contract, r.fence.Skip(), after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []usdcPending
	for rows.Next() {
		var p usdcPending
		if err = rows.Scan(&p.key.ChainID, &p.key.TxHash, &p.key.Ordinal, &p.recipient); err != nil {
			return nil, err
		}
		keys = append(keys, p)
	}
	return keys, rows.Err()
}

func usdcSleep(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
