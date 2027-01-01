package gateway

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
	"github.com/smisla-net/huetix/backend/gateway/tonworker"
)

const (
	sourcePoll      = 2 * time.Second
	sourceReadyLag  = 64
	sourceStatusTTL = 2*sourcePoll + 20*time.Second
)

var errDeliveryState = errors.New("callback delivery state unavailable")

type Workers struct {
	workspace        *workspaceBSC
	sources          *workspaceSources
	db               *sql.DB
	scanner          *scanner.Worker
	settlement       *settlement.Worker
	delivery         delivery.Worker
	sourceConfig     SourceStatus
	reserveInvalid   bool
	tonScanner       *tonworker.Worker
	tonSourceRefused bool
	tonQuote         func(context.Context) (orderstore.TONQuote, error)
	tonUSDTQuote     func(context.Context) (orderstore.TONQuote, error)
	usdc             *usdcRuntime
	bnb              *bnbRuntime
	tron             *tronRuntime
	eth              *ethRuntime
}

// NewWorkers uses the same restricted database as HTTP. Settlement and delivery
// can drain durable work even when the source is unconfigured or unavailable.
func NewWorkers(db *sql.DB, endpoint string) (*Workers, error) {
	return NewWorkersWithRPCConfig(db, RPCConfig{primary: strings.TrimSpace(endpoint)})
}

func NewWorkersWithRPCConfig(db *sql.DB, cfg RPCConfig) (*Workers, error) {
	settler, err := settlement.NewWorker(db, freezeCallback)
	return newWorkersWithSettlement(db, cfg, settler, err)
}

// NewWorkersWithFixedFiatReadDrain selects the BSC settlement worker that
// reads saved fixed-fiat terms. This selection leaves issuance and callback
// routing to the verified startup profile.
func NewWorkersWithFixedFiatReadDrain(ctx context.Context, db *sql.DB, cfg RPCConfig) (*Workers, error) {
	settler, err := settlement.NewFixedFiatReadDrainWorker(ctx, db, freezeCallback)
	return newWorkersWithSettlement(db, cfg, settler, err)
}

// NewWorkersWithFixedFiatManualCommon selects the stock BSC settler with
// the common saved-term decoder. It must use the startup-admitted same pool;
// other rails and the existing callback delivery worker are unchanged.
func NewWorkersWithFixedFiatManualCommon(ctx context.Context, db *sql.DB, cfg RPCConfig, admission *FixedFiatRuntimeHTTPAdmission) (*Workers, error) {
	if !admission.matchesCommon(db) {
		return nil, errFixedFiatRuntimeUnattested
	}
	step := FixedFiatManualCommonMigration()
	digest := sha256.Sum256([]byte(step.DDL + "\x00" + step.Grants))
	settler, err := settlement.NewManualFiatReadDrainV2Worker(ctx, db, freezeCallback, digest)
	return newWorkersWithSettlement(db, cfg, settler, err)
}

func newWorkersWithSettlement(db *sql.DB, cfg RPCConfig, settler *settlement.Worker, err error) (*Workers, error) {
	if err != nil {
		return nil, errors.New("payment settlement initialization failed")
	}
	w := &Workers{
		db: db, settlement: settler,
		delivery:       delivery.Worker{Queue: delivery.PGQueue{DB: db}, Sender: delivery.HTTPS{}},
		sourceConfig:   SourceStatus{State: "unconfigured", ActiveSource: "none", FailoverState: "disabled"},
		reserveInvalid: cfg.reserveInvalid,
	}
	if cfg.primary != "" {
		policy := scanner.Config{Poll: sourcePoll, ReadyMaxLag: sourceReadyLag,
			PrimaryHistoryMaxAge: cfg.primaryHistoryMaxAge, ReserveHistoryMaxAge: cfg.reserveHistoryMaxAge}
		w.scanner, err = scanner.NewWorkerWithReserve(db, cfg.primary, cfg.reserve, policy)
		if err != nil && cfg.reserve != "" {
			// Invalid optional reserve configuration never takes down a good
			// primary. This branch performs no provider network requests.
			w.reserveInvalid = true
			policy.ReserveHistoryMaxAge = 0
			w.scanner, err = scanner.NewWorker(db, cfg.primary, policy)
		}
	}
	if err != nil || cfg.primaryInvalid || (cfg.primary == "" && cfg.reserveInvalid) {
		w.sourceConfig.State = "unavailable"
		w.sourceConfig.LastError = "invalid BSC RPC configuration"
	}
	return w, nil
}

// NoteTONSourceConfigurationRefused records a sanitized boot outcome. Like
// ConfigureTON, call this before taking the Payments snapshot or starting Run.
func (w *Workers) NoteTONSourceConfigurationRefused() {
	if w != nil {
		w.tonSourceRefused = true
	}
}

func (w *Workers) Payments() PaymentServices {
	var ready func(string) bool
	mode := owner.TONSourceNotConfigured
	if w.tonSourceRefused {
		mode = owner.TONSourceConfigurationRefused
	}
	if w.tonScanner != nil {
		ready = w.tonScanner.Ready
		mode = owner.TONSourcePrimaryOnly
	}
	return PaymentServices{workspace: w.workspace, sources: w.sources, Ready: w.recipientReady, BSCUSDTObservation: w.bscUSDTObservation, DeliveryState: w.deliveryState, SourceStatus: w.sourceStatus, BuyerConfirming: w.buyerConfirming, TONCatalog: true, TONSourceMode: mode, TONReady: ready, TONQuote: w.tonQuote, TONUSDTQuote: w.tonUSDTQuote, usdc: w.usdc, bnb: w.bnb, tron: w.tron, eth: w.eth}
}

// Run starts the worker loops and returns after cancellation and shutdown. The
// caller retains ownership of the database until Run returns.
func (w *Workers) Run(ctx context.Context) error {
	var workers sync.WaitGroup
	if w.sources != nil {
		workers.Go(func() { w.sources.run(ctx) })
	}
	if w.workspace != nil {
		workers.Go(func() { w.workspace.run(ctx) })
	}
	if w.scanner != nil {
		workers.Go(func() { w.scanner.Run(ctx) })
		workers.Go(func() { w.runBuyerConfirmations(ctx) })
	}
	if w.tonScanner != nil {
		workers.Go(func() { w.tonScanner.Run(ctx) })
	}
	if w.usdc != nil {
		workers.Go(func() { w.usdc.observe(ctx) })
		workers.Go(func() { w.usdc.settle(ctx) })
	}
	if w.bnb != nil {
		if w.bnb.preview != nil {
			workers.Go(func() { w.bnb.runBuyerPreview(ctx) })
		}
		workers.Go(func() { w.bnb.observe(ctx) })
		workers.Go(func() { w.bnb.settle(ctx) })
	}
	if w.eth != nil {
		if w.eth.cfg.DelegatedSchema {
			workers.Go(func() { runDelegatedSettlement(ctx, w.eth.db) })
			if d := w.eth.delegated; d != nil {
				workers.Go(func() { d.runSourceGate(ctx) })
				workers.Go(func() { d.runDiscovery(ctx) })
				workers.Go(func() { d.runProofs(ctx) })
			}
		}
		if w.eth.cfg.Native {
			workers.Go(func() { w.eth.runNativeSettlement(ctx) })
			if w.eth.nativeSource != nil {
				workers.Go(func() { w.eth.runNativeScan(ctx) })
				if w.eth.cfg.NativeBuyerPreview && (w.eth.delegated == nil || len(w.eth.delegated.active) == 0) {
					workers.Go(func() { w.eth.runNativeBuyerPreview(ctx) })
				}
			}
		}
		workers.Go(func() { w.eth.runSettlement(ctx) })
		if w.eth.source != nil {
			workers.Go(func() { w.eth.runScan(ctx) })
			if w.eth.cfg.TokenBuyerPreview {
				workers.Go(func() { w.eth.runBuyerPreview(ctx) })
			}
		}
	}
	if w.tron != nil {
		if w.tron.preview != nil {
			workers.Go(func() { w.tron.preview.run(ctx) })
		}
		if w.tron.scanner != nil {
			workers.Go(func() { w.tron.scanner.Run(ctx) })
			workers.Go(func() { w.tron.qualifyTRX(ctx) })
			workers.Go(func() { w.tron.initWatches(ctx) })
		}
		workers.Go(func() { w.tron.settle(ctx) })
	}
	workers.Go(func() { w.runTONSettlement(ctx) })
	workers.Go(func() {
		w.settlement.Run(ctx, func(error) { slog.Warn("payment settlement queue unavailable") })
	})
	workers.Go(func() {
		w.delivery.Run(ctx, func(error) {
			if ctx.Err() == nil {
				slog.Warn("payment callback queue unavailable")
			}
		})
	})
	workers.Wait()
	return nil
}

func (w *Workers) recipientReady(ctx context.Context, recipient string) (bool, error) {
	if w.scanner == nil {
		return false, nil
	}
	return w.scanner.Ready(ctx, recipient)
}

func (w *Workers) sourceStatus(ctx context.Context) SourceStatus {
	ctx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	s := w.sourceConfig
	if w.scanner != nil {
		s = w.readRuntimeSourceStatus(ctx)
	}
	// A rejected optional reserve must not hide the active source's own
	// enforced retry schedule.
	if w.reserveInvalid && s.FailoverState != "cooldown" {
		s.FailoverState = "reserve_unavailable"
	}
	switch s.State {
	case "starting", "unconfigured", "unavailable":
		// After restart an unavailable RPC cannot populate the scanner's memory
		// with the saved range. Report it directly without changing the cursor.
		w.readSavedSourceStatus(ctx, &s)
	case "gap":
		if s.Cursor == nil {
			w.readSavedSourceStatus(ctx, &s)
		}
	}
	// A saved-cursor read can straddle the retry deadline or the next response.
	if s.LastError == primaryHTTP429Diagnostic && (w.scanner == nil || !w.scanner.Status().PrimaryHTTP429At(time.Now())) {
		s.LastError = scanner.ErrUnavailable.Error()
	}
	return s
}

func (w *Workers) readRuntimeSourceStatus(ctx context.Context) SourceStatus {
	scan := w.scanner
	original, now := scan.ReadinessSnapshot(), time.Now()
	s := projectSourceStatus(original.Status, now)
	if s.Finalized == nil || original.Error != "" || !sourceQualificationReady(original.Status) || !runtimeSourceFresh(original.LastCheck, now) {
		return s
	}
	// A bootstrap cursor is insufficient. Read one current recipient with
	// an eligible project and a checked range. An ahead cursor may identify
	// a forward publication, but cannot itself make the source ready.
	before := original
	cursor := w.readAnyRecipientReady(ctx, &s)
	retried := cursor.Valid && cursor.Int64 >= 0 && uint64(cursor.Int64) > before.Finalized
	if retried {
		var retry bool
		before, retry = scan.RetryCursorPublication(ctx, original, uint64(cursor.Int64))
		if !retry {
			return projectSourceStatus(before.Status, time.Now())
		}
		s = projectSourceStatus(before.Status, time.Now())
		cursor = w.readAnyRecipientReady(ctx, &s)
	}
	after, now := scan.ReadinessSnapshot(), time.Now()
	if retried && (ctx.Err() != nil || !runtimeSourceFresh(original.LastCheck, now) ||
		!scan.CursorPublicationCurrent(original, after, now)) {
		return projectSourceStatus(after.Status, now)
	}
	if !scan.CursorReadCurrent(before, after, now) {
		return projectSourceStatus(after.Status, now)
	}
	return finishRuntimeSourceStatus(s, before.Status, after.Status, cursor, now)
}

// The SQL read checked one recipient against before.Finalized. Same-lane
// progress need not rotate the failover generation. Carry a positive to the
// new tip only while that same cursor meets the lag bound, the observation
// is fresh and the known gap is unchanged. The height-only witness cannot
// tell whether a newly observed gap involves the same recipient. This
// affects only /runtime.
func finishRuntimeSourceStatus(s SourceStatus, before, after scanner.Status, cursor sql.NullInt64, now time.Time) SourceStatus {
	if !sourceQualificationReady(after) || after.SourceGeneration != before.SourceGeneration ||
		after.Error != "" || after.Finalized < before.Finalized ||
		!runtimeSourceFresh(before.LastCheck, now) || !runtimeSourceFresh(after.LastCheck, now) ||
		after.GapRecipient != before.GapRecipient || after.GapReason != before.GapReason ||
		after.GapFrom != before.GapFrom || after.GapTo != before.GapTo {
		return projectSourceStatus(after, now)
	}
	if after.Finalized == before.Finalized || !s.Ready {
		return s
	}
	current := projectSourceStatus(after, now)
	if cursor.Valid && cursor.Int64 >= 0 {
		height := uint64(cursor.Int64)
		setRuntimeRecipientReady(&current, height <= after.Finalized && after.Finalized-height <= sourceReadyLag)
	}
	return current
}

func runtimeSourceFresh(lastCheck, now time.Time) bool {
	age := now.Sub(lastCheck)
	return !lastCheck.IsZero() && 0 <= age && age <= sourceStatusTTL
}

func sourceQualificationReady(st scanner.Status) bool {
	if st.RecoveryState == "" || st.RecoveryState == "disabled" {
		return true // compatibility for a single endpoint and pre-worker tests
	}
	return st.RecoveryState == "ready" && st.LastPassOK && (st.ActiveSource == "primary" || st.ActiveSource == "reserve") &&
		st.SourceGeneration == st.CheckedGeneration
}

func sourceAliases(st scanner.Status) (active, recovery, held string) {
	switch st.ActiveSource {
	case "primary", "reserve":
		active = st.ActiveSource
	default:
		active = "none"
	}
	switch st.RecoveryState {
	case "ready", "starting", "switching", "hold", "blocked", "cooldown", "disabled":
		recovery = st.RecoveryState
	case "":
		recovery = "disabled"
	default:
		recovery = "hold"
	}
	switch st.HeldSource {
	case "primary", "reserve", "both":
		held = st.HeldSource
	}
	return
}

const primaryHTTP429Diagnostic = "BSC RPC unavailable: HTTP 429 rate limit"

func projectSourceStatus(st scanner.Status, now time.Time) SourceStatus {
	active, recovery, held := sourceAliases(st)
	s := SourceStatus{State: "starting", ActiveSource: active, FailoverState: recovery, HeldSource: held}
	if st.LastCheck.IsZero() {
		return s
	}
	if st.Finalized != 0 {
		finalized := int64(st.Finalized)
		s.Finalized = &finalized
	}
	if st.Cursor != 0 {
		cursor := int64(st.Cursor)
		s.Cursor = &cursor
	}
	s.setReportedLag()
	switch {
	case st.GapReason != "":
		s.State = "gap"
		s.LastError = gapDiagnostic(st.GapFrom, st.GapTo, st.GapReason)
	case st.Error != "":
		s.State, s.LastError = "unavailable", sourceDiagnostic(st.Error)
		if st.PrimaryHTTP429At(now) {
			s.LastError = primaryHTTP429Diagnostic
		}
	case !sourceQualificationReady(st):
		s.State, s.LastError = "unavailable", "source qualification pending"
	case !runtimeSourceFresh(st.LastCheck, now):
		s.State, s.LastError = "unavailable", "scanner status stale"
	case st.Cursor != 0 && st.Lag > sourceReadyLag:
		s.State = "catching_up"
	default:
		s.State = "waiting_for_cursor"
	}
	return s
}

func (w *Workers) readAnyRecipientReady(ctx context.Context, s *SourceStatus) sql.NullInt64 {
	var cursor sql.NullInt64
	err := w.db.QueryRowContext(ctx, `SELECT (
   SELECT c.height FROM huetix_m0.scan_cursors c JOIN huetix_m0.recipients r ON r.address=c.recipient
   JOIN huetix_m0.projects p ON p.id=r.project_id AND p.current_address=r.address
   WHERE NOT c.incident AND c.checked AND c.last_error IS NULL AND r.start_height IS NOT NULL
   AND p.callback_version IS NOT NULL AND c.height >= $1::bigint - $2::bigint
   ORDER BY (c.height <= $1::bigint) DESC, c.height DESC LIMIT 1
 )`, *s.Finalized, sourceReadyLag).Scan(&cursor)
	if err != nil {
		s.Ready = false
		if s.LastError == "" {
			s.State, s.LastError = "unavailable", "scanner storage or connection unavailable"
		}
		return sql.NullInt64{}
	}
	setRuntimeRecipientReady(s, cursor.Valid && cursor.Int64 >= 0 && cursor.Int64 <= *s.Finalized)
	return cursor
}

func setRuntimeRecipientReady(s *SourceStatus, ready bool) {
	s.Ready = ready
	if s.Ready && s.State == "waiting_for_cursor" {
		s.State = "ready"
	}
}

func (w *Workers) readSavedSourceStatus(ctx context.Context, s *SourceStatus) {
	var cursor, first, last sql.NullInt64
	var reason sql.NullString
	err := w.db.QueryRowContext(ctx, `SELECT anchor.height,g.lo,g.hi,g.why
 FROM (SELECT COALESCE(min(height) FILTER(WHERE NOT incident),min(height)) AS height FROM huetix_m0.scan_cursors) anchor LEFT JOIN (
   SELECT address,lo,hi,why FROM (
     SELECT recipient AS address,COALESCE(gap_from,height+1) AS lo,COALESCE(gap_to,height+1) AS hi,
       COALESCE(last_error,'finalized contradiction') AS why
       FROM huetix_m0.scan_cursors WHERE incident OR last_error IS NOT NULL
     UNION ALL
     SELECT r.address,COALESCE(r.start_height,0),COALESCE(r.start_height,0),'issued obligations lack a durable cursor'
       FROM huetix_m0.recipients r WHERE NOT EXISTS(SELECT 1 FROM huetix_m0.scan_cursors c WHERE c.recipient=r.address)
       AND (r.start_height IS NOT NULL OR EXISTS(SELECT 1 FROM huetix_m0.orders o WHERE o.recipient=r.address))
   ) gaps ORDER BY lo,address LIMIT 1
 ) g ON true`).Scan(&cursor, &first, &last, &reason)
	if err != nil {
		return
	}
	if cursor.Valid {
		s.Cursor = &cursor.Int64
		s.setReportedLag()
	}
	if reason.Valid && first.Valid && last.Valid && first.Int64 >= 0 && last.Int64 >= first.Int64 {
		s.State = "gap"
		s.LastError = gapDiagnostic(uint64(first.Int64), uint64(last.Int64), reason.String)
	}
}

// A failed scan can advance the reported finalized height while retaining its
// previous cursor and cached lag. Derive the diagnostic from the displayed pair.
func (s *SourceStatus) setReportedLag() {
	s.Lag = nil
	if s.Cursor != nil && s.Finalized != nil && *s.Cursor >= 0 && *s.Finalized >= *s.Cursor {
		lag := *s.Finalized - *s.Cursor
		s.Lag = &lag
	}
}

func gapDiagnostic(first, last uint64, reason string) string {
	return fmt.Sprintf("blocks %d–%d: %s", first, last, sourceDiagnostic(reason))
}

func sourceDiagnostic(reason string) string {
	// Accept only the scanner's known error classes from persistent storage.
	// Recipient addresses, RPC credentials and raw provider/driver text stay private.
	first, _, _ := strings.Cut(reason, "\n") // errors.Join may include raw storage diagnostics after the scanner error.
	switch first {
	case scanner.ErrSourceHold.Error(), scanner.ErrSourceBehind.Error(), scanner.ErrRange.Error(), scanner.ErrInvalid.Error(), scanner.ErrCursor.Error(),
		"finalized contradiction", "issued obligations lack a durable cursor", "scanner storage or connection unavailable",
		"BSC RPC unavailable: stale finalized timestamp", "BSC RPC unavailable: finalized head behind cursor":
		return first
	}
	for _, class := range []error{scanner.ErrUnavailable, scanner.ErrFinality} {
		if first == class.Error() || strings.HasPrefix(first, class.Error()+": ") {
			return class.Error()
		}
	}
	return "scanner coverage unavailable"
}

func (w *Workers) deliveryState(ctx context.Context, project, trade string) (string, error) {
	var state string
	err := w.db.QueryRowContext(ctx, `SELECT COALESCE(d.state,'pending')
 FROM huetix_m0.callback_outbox o LEFT JOIN huetix_m0.callback_delivery d ON d.event_id=o.event_id
 WHERE o.project_id=$1 AND o.trade_id=$2`, project, trade).Scan(&state)
	if err != nil {
		return "", errDeliveryState
	}
	switch state {
	case "pending", "sending":
		return "pending", nil
	case "retry":
		return "retry", nil
	case "delivered":
		return "acknowledged", nil
	default:
		return "", errDeliveryState
	}
}

func freezeCallback(_ context.Context, event settlement.Event, order settlement.Order, secret []byte) ([]byte, error) {
	snapshot := delivery.Snapshot{
		ProjectID: order.ProjectID, TradeID: order.TradeID, OrderID: order.ExternalID,
		Destination: order.Callback.Destination, KeyRef: order.Callback.KeyRef, KeyVersion: order.Callback.KeyVersion,
		USD: order.PriceUSD, USDT: order.FinalUSDT, Recipient: order.Recipient,
	}
	key := delivery.SigningKey{ProjectID: order.ProjectID, Ref: order.Callback.KeyRef, Version: order.Callback.KeyVersion, Secret: secret}
	message, err := delivery.Freeze(snapshot, event.Key.TxHash, key)
	return message.Body, err
}
