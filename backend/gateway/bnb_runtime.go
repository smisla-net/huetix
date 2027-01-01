package gateway

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/bscassetquote"
	"github.com/smisla-net/huetix/backend/gateway/orderhttp"
)

type bnbRuntime struct {
	preview  *bnbBuyerPreview
	db       *sql.DB
	pilot    *bnbstore.GrossPilot
	observer *BNBObservationWorker
	quote    func(context.Context) (bnbstore.NativeQuote, error)
}

var errBNBConfig = errors.New("optional native BSC pilot configuration unavailable")

func currentBNBQuote(ctx context.Context) (bnbstore.NativeQuote, error) {
	q, err := bscassetquote.Fetch(ctx, bnbsource.Method)
	if err != nil {
		return bnbstore.NativeQuote{}, errBNBConfig
	}
	return bnbstore.NativeQuote{Method: q.Method, RateUSDPerAsset: q.RateUSDPerAsset, SourceVersion: q.SourceVersion, ObservedAt: q.ObservedAt}, nil
}

// ConfigureBNB preserves stock history even if the optional source/approval
// is absent. It reads only protected operator files, never an HTTP-supplied
// profile or the existing USDT/USDC endpoint.
func (w *Workers) ConfigureBNB(cfg BNBRuntimeConfig) error {
	if !cfg.Schema {
		return nil
	}
	w.bnb = &bnbRuntime{db: w.db}
	if cfg.SourceFile == "" || cfg.PilotFile == "" {
		if cfg.Issuance || cfg.SourceFile != "" || cfg.PilotFile != "" {
			return errBNBConfig
		}
		return nil
	}
	endpoint, err := readRPCConfigFile(cfg.SourceFile)
	if err != nil || endpoint == "" {
		return errBNBConfig
	}
	p, err := readBNBPilotFile(cfg.PilotFile)
	if err != nil {
		return errBNBConfig
	}
	sum := sha256.Sum256([]byte(endpoint))
	p.SourceDigest = hex.EncodeToString(sum[:])
	catchupRPS := 0
	if cfg.ParallelCatchup {
		rps, ok := bnbConfiguredRPS(cfg.CatchupRPS)
		if ok {
			catchupRPS = rps
		} else {
			slog.Warn("optional BSC native catch-up budget refused")
		}
	}
	src, err := bnbsource.NewPacedGrossDirectClient(endpoint, p.Recipient, catchupRPS)
	if err != nil {
		return errBNBConfig
	}
	if err := w.configureBNBSource(p, src, cfg.Issuance, currentBNBQuote); err != nil {
		return err
	}
	if catchupRPS > 0 {
		w.bnb.observer.cfg.ParallelCatchup = true
		w.bnb.observer.cfg.MaxBlocks = 8
	}
	if cfg.BuyerPreview {
		w.bnb.preview = &bnbBuyerPreview{source: src}
	}
	if cfg.ReserveSourceFile != "" {
		reserveRPS, _ := bnbConfiguredRPS(cfg.ReserveRPS)
		reserve, err := readBNBReserve(cfg.ReserveSourceFile, endpoint, p.Recipient, reserveRPS)
		if err != nil {
			slog.Warn("optional BSC native reserve configuration refused")
		} else {
			w.bnb.observer.cfg.Reserve = reserve
		}
	}
	return nil
}

func bnbConfiguredRPS(raw string) (int, bool) {
	rps, err := strconv.Atoi(raw)
	if err != nil || strconv.Itoa(rps) != raw || rps < 1 || rps > bnbsource.MaxPacedReadsPerSecond {
		return 0, false
	}
	return rps, true
}

func readBNBReserve(path, primary, recipient string, reserveRPS int) (*bnbsource.Client, error) {
	if reserveRPS < 1 || reserveRPS > bnbsource.MaxPacedReadsPerSecond {
		return nil, errBNBConfig
	}
	f, err := os.Lstat(path)
	if err != nil || !f.Mode().IsRegular() || f.Mode().Perm()&0077 != 0 {
		return nil, errBNBConfig
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errBNBConfig
	}
	defer file.Close()
	s, err := file.Stat()
	if err != nil || !os.SameFile(f, s) || !s.Mode().IsRegular() || s.Mode().Perm()&0077 != 0 {
		return nil, errBNBConfig
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxRPCFileSize+1))
	backup := strings.TrimSpace(string(raw))
	if err != nil || len(raw) > maxRPCFileSize || !distinctBNBHosts(primary, backup) {
		return nil, errBNBConfig
	}
	return bnbsource.NewPacedGrossDirectClient(backup, recipient, reserveRPS)
}

func distinctBNBHosts(primary, backup string) bool {
	p, pErr := url.Parse(primary)
	r, rErr := url.Parse(backup)
	if pErr != nil || rErr != nil || r.Hostname() == "" || p.Hostname() == "" {
		return false
	}
	return !strings.EqualFold(strings.TrimSuffix(p.Hostname(), "."), strings.TrimSuffix(r.Hostname(), "."))
}

func (w *Workers) configureBNBSource(p bnbstore.GrossPilot, src *bnbsource.Client, issue bool,
	quote func(context.Context) (bnbstore.NativeQuote, error)) error {
	if !p.Validate() || src == nil || issue && quote == nil {
		return errBNBConfig
	}
	observer, err := NewBNBObservationWorker(w.db, src, BNBObservationConfig{Enabled: true})
	if err != nil {
		return errBNBConfig
	}
	observer.grossRecipient, observer.grossPilot = p.Recipient, &p
	w.bnb = &bnbRuntime{db: w.db, pilot: &p, observer: observer}
	if issue {
		w.bnb.quote = quote
	}
	return nil
}

// Exact, bounded and duplicate-free. The key never belongs in the approval
// file: it is already in the project's frozen callback version.
func readBNBPilotFile(path string) (bnbstore.GrossPilot, error) {
	var p bnbstore.GrossPilot
	f, err := os.Open(path)
	if err != nil {
		return p, errBNBConfig
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > 4096 {
		return p, errBNBConfig
	}
	d := json.NewDecoder(io.LimitReader(f, 4097))
	first, err := d.Token()
	if err != nil || first != json.Delim('{') {
		return p, errBNBConfig
	}
	seen := make(map[string]bool, 6)
	for d.More() {
		raw, err := d.Token()
		key, ok := raw.(string)
		if err != nil || !ok || seen[key] {
			return p, errBNBConfig
		}
		seen[key] = true
		switch key {
		case "project_id":
			err = d.Decode(&p.Project)
		case "recipient":
			err = d.Decode(&p.Recipient)
		case "callback_version":
			err = d.Decode(&p.CallbackVersion)
		case "usdc_successor_callback_version":
			var version *int64
			err = d.Decode(&version)
			if err == nil {
				if version == nil || *version <= 0 {
					return p, errBNBConfig
				}
				p.USDCSuccessorCallbackVersion = *version
			}
		case "callback_destination":
			err = d.Decode(&p.Destination)
		case "callback_key_sha256":
			err = d.Decode(&p.KeyDigest)
		default:
			return p, errBNBConfig
		}
		if err != nil {
			return p, errBNBConfig
		}
	}
	last, err := d.Token()
	if err != nil || last != json.Delim('}') ||
		p.USDCSuccessorCallbackVersion != 0 && p.USDCSuccessorCallbackVersion <= p.CallbackVersion {
		return p, errBNBConfig
	}
	for _, field := range []string{"project_id", "recipient", "callback_version", "callback_destination", "callback_key_sha256"} {
		if !seen[field] {
			return p, errBNBConfig
		}
	}
	if _, err = d.Token(); !errors.Is(err, io.EOF) {
		return p, errBNBConfig
	}
	return p, nil
}

func (r *bnbRuntime) dispatch(checkout string) *orderhttp.BNBDispatch {
	if r == nil {
		return nil
	}
	return &orderhttp.BNBDispatch{
		BuyerConfirming: r.preview.confirming, Issuer: r.issuer(checkout, r.pilot),
		Reader: orderhttp.BNBSQLReader{DB: r.db}, Scope: r.capability,
	}
}

func (r *bnbRuntime) issuer(checkout string, p *bnbstore.GrossPilot) bnbstore.Issuer {
	issuer := bnbstore.Issuer{DB: r.db, Quote: r.quote, CheckoutOrigin: checkout, Pilot: p}
	if r.observer != nil && p != nil {
		issuer.AcquireProof = r.observer.holdGrossProof
		if p.WorkspaceGeneration > 0 {
			issuer.TrackIssue = r.observer.trackWorkspaceIssue
		}
		issuer.CaptureProofRefresh = func(project string) func(context.Context) bool {
			if p.Project != project {
				return nil
			}
			return r.observer.captureGrossRefresh(project, p.Recipient)
		}
	}
	return issuer
}

func (r *bnbRuntime) capability(ctx context.Context, project string) (orderhttp.BNBCapability, bool, error) {
	if r == nil || r.observer == nil {
		return orderhttp.BNBCapability{}, false, nil
	}
	p := r.observer.pilotFor(project)
	if p == nil {
		return orderhttp.BNBCapability{}, false, nil
	}
	c := orderhttp.BNBCapability{Recipient: p.Recipient, Issuance: r.quote != nil}
	bound, err := (bnbstore.Store{DB: r.db}).GrossCallbackCompatible(ctx, *p)
	if err != nil {
		return orderhttp.BNBCapability{}, true, errBNBConfig
	}
	c.Enabled = bound
	// Exact immutable callback row was locally qualified at admission.
	c.Callback = bound
	if bound {
		c.Ready, err = r.observer.Ready(ctx, project, p.Recipient)
	}
	return c, true, err
}

func (r *bnbRuntime) observe(ctx context.Context) {
	if r.pilot == nil || r.observer == nil {
		return
	}
	store := bnbstore.Store{DB: r.db}
	var observerLog bnbObservationLog
	for ctx.Err() == nil {
		report := bnbObservationReport{stage: bnbStageAdmission}
		check, done := context.WithTimeout(ctx, 12*time.Second)
		p := *r.pilot
		admitted, err := store.GrossPilotState(check, p)
		if !admitted && err == nil && r.quote != nil {
			report.at(bnbStageBoundary)
			var bound bnbsource.Boundary
			bound, err = r.observer.source.Bound(check)
			if err == nil && freshBNBHead(bound.Head()) {
				report.at(bnbStageProof)
				pin, e := r.observer.source.CheckGrossDirectRecipient(check, bound, p.Recipient)
				err = e
				if err == nil {
					report.at(bnbStageAdmission)
					err = store.AdmitGrossPilot(check, p, r.observer.source, pin)
					admitted = err == nil
				}
			} else if err == nil {
				report.status(bnbOutcomeBlocked, bnbReasonStaleHead)
			}
		}
		if admitted && err == nil {
			report.at(bnbStagePersistence)
			err = r.observer.Prepare(check)
		}
		done()
		if admitted && err == nil {
			break
		}
		if report.outcome == "" {
			report.status(bnbOutcomeBlocked, bnbReasonNotAdmitted)
		}
		report.complete(0, err)
		if ctx.Err() == nil {
			observerLog.emit(time.Now(), slog.Default(), report)
		}
		if !usdcSleep(ctx, 2*time.Second) {
			return
		}
	}
	r.runBNBScans(ctx, &observerLog)
}

func (r *bnbRuntime) runBNBScans(ctx context.Context, observerLog *bnbObservationLog) {
	for ctx.Err() == nil {
		var report bnbObservationReport
		started := time.Now()
		advanced, err := r.observer.step(ctx, &report)
		if ctx.Err() == nil {
			observerLog.emit(time.Now(), slog.Default(), report)
		}
		pause := r.observer.observationPause(report, advanced, err, time.Since(started))
		if !usdcSleep(ctx, pause) || !r.observer.waitWorkspaceIssues(ctx, report, advanced, err) {
			return
		}
	}
}

func (r *bnbRuntime) settle(ctx context.Context) {
	consumer := bnbstore.Consumer{DB: r.db}
	for ctx.Err() == nil {
		dbCtx, done := context.WithTimeout(ctx, 3*time.Second)
		rows, err := r.db.QueryContext(dbCtx, `SELECT o.tx_hash FROM huetix_m0.bnb_observations o
		 JOIN huetix_m0.bnb_settlement_fences f ON (f.project_id,f.recipient)=(o.project_id,o.recipient)
		 JOIN huetix_m0.bnb_scan_state s ON s.singleton
		 WHERE f.held_at IS NULL AND s.held_hash IS NULL AND NOT s.probe_checking
           AND EXISTS(SELECT FROM huetix_m0.bnb_gross_pilot g WHERE (g.project_id,g.recipient)=(o.project_id,o.recipient))
		   AND NOT EXISTS(SELECT FROM huetix_m0.bnb_settlement_results d
		             WHERE (d.chain_id,d.method,d.tx_hash)=(o.chain_id,o.method,o.tx_hash))
		 ORDER BY o.block_height,o.tx_index LIMIT 32`)
		var jobs []string
		if err == nil {
			for rows.Next() {
				var id string
				if rows.Scan(&id) == nil && strings.HasPrefix(id, "0x") {
					jobs = append(jobs, id)
				}
			}
			if rows.Err() != nil {
				jobs = nil
			}
			rows.Close()
		}
		done()
		for _, id := range jobs {
			booking, finish := context.WithTimeout(ctx, 3*time.Second)
			_, _ = consumer.Process(booking, id)
			finish()
		}
		if !usdcSleep(ctx, time.Second) {
			return
		}
	}
}
