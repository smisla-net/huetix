package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
)

// USDCRecoveryProfile is an explicitly selected recovery window, not a
// source discovery mechanism. With all three inputs unset the existing
// single-source contracts and issuance behaviour remain unchanged.
type USDCRecoveryProfile struct {
	ReserveFile, PrimaryHistory, ReserveHistory string
	USDT                                        RPCConfig
}

var errUSDCRecoveryProfile = errors.New("USDC drain source profile refused")

func (cfg USDCRuntimeConfig) recoveryPair(endpoint string, source *scanner.HTTP) (*scanner.USDCRecovery, error) {
	p := cfg.Recovery
	if p.ReserveFile == "" && p.PrimaryHistory == "" && p.ReserveHistory == "" {
		return nil, nil
	}
	age, ea := readRPCHistoryAge(p.PrimaryHistory, true)
	depth, ed := readRPCHistoryAge(p.ReserveHistory, true)
	if cfg.Issuance || cfg.Preview || cfg.AttemptSample ||
		ea != nil || ed != nil || age == 0 || depth == 0 || source == nil {
		return nil, errUSDCRecoveryProfile
	}
	st, err := os.Lstat(p.ReserveFile)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
		return nil, errUSDCRecoveryProfile
	}
	f, err := os.Open(p.ReserveFile)
	if err != nil {
		return nil, errUSDCRecoveryProfile
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(st, current) || !current.Mode().IsRegular() || current.Mode().Perm()&0077 != 0 {
		return nil, errUSDCRecoveryProfile
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxRPCFileSize+1))
	if err != nil || len(raw) > maxRPCFileSize {
		return nil, errUSDCRecoveryProfile
	}
	reserve := strings.TrimSpace(string(raw))
	// Different hosts are necessary, never evidence of independence.
	// NewHTTP permits plain HTTP only on literal loopback fixture addresses.
	for _, other := range []string{endpoint, p.USDT.primary, p.USDT.reserve} {
		if other != "" && !distinctBNBHosts(other, reserve) {
			return nil, errUSDCRecoveryProfile
		}
	}
	backup, err := scanner.NewHTTP(reserve, 8192)
	if err != nil {
		return nil, errUSDCRecoveryProfile
	}
	route, err := scanner.NewUSDCRecovery(source, backup, age, depth, usdcRuntimeMaxBlocks)
	if err != nil {
		backup.Close()
		return nil, errUSDCRecoveryProfile
	}
	return route, nil
}

// Candidate admission always uses the existing bounded transaction with
// established=false. It can never persist a conflict from a novel endpoint.
func (s usdcObservationRange) CommitTokenAdmissionRange(ctx context.Context, c []scanner.Cursor, h scanner.Header, events []scanner.Event) error {
	s.established = false
	return s.CommitRange(ctx, c, h, events)
}

func (w *USDCObservationWorker) recoveryAnchors(ctx context.Context, since uint64) ([]scanner.Cursor, error) {
	rows, err := w.store.DB.QueryContext(ctx, `SELECT DISTINCT height,block_hash FROM huetix_m0.usdc_scan_cursors
		WHERE NOT incident AND block_time >= $1 ORDER BY height DESC,block_hash LIMIT 65`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var anchors []scanner.Cursor
	for rows.Next() {
		var c scanner.Cursor
		if err := rows.Scan(&c.Height, &c.Hash); err != nil {
			return nil, err
		}
		anchors = append(anchors, c)
	}
	return anchors, rows.Err()
}

// No readiness publication in this mode. Preserve the saved watch even
// across a rejected admission; only a fully verified bounded range can
// advance via CommitObservations. Settlement uses this same store and fence.
func (w *USDCObservationWorker) recoverUSDC(ctx context.Context, cp []scanner.Cursor, caughtUp *bool, didReconcile bool, reconcileErr error) (bool, error) {
	var end scanner.Header
	store := usdcObservationRange{Store: w.store, checkpoint: cp, end: &end, applyGate: w.applyGate}
	if active, _ := w.recovery.ColdSource(); active != nil {
		// An already trusted lane keeps the ordinary double-read incident
		// rule. A switch uses GuardStore, which disables Halt and forces
		// CommitTokenAdmissionRange instead of this established route.
		store.established = true
		store.recheck = active.Header
	}
	var floor uint64
	head, advanced, err := w.recovery.Step(ctx, w.recoveryAnchors, func(ctx context.Context, since uint64) (scanner.Store, error) {
		floor = since
		// The normal snapshot above checked the saturation fence. The
		// same observer holds w.mu, so no other observation can add a
		// proof between that check and this bounded, read-only selection.
		rows, err := w.store.DB.QueryContext(ctx, `WITH first AS (
		 SELECT height,block_hash FROM huetix_m0.usdc_scan_cursors
		 WHERE NOT incident AND block_time >= $1 AND NOT (recipient=ANY(coalesce($2::text[],'{}')))
		 ORDER BY height,recipient LIMIT 1)
		SELECT recipient,c.height,c.block_hash FROM huetix_m0.usdc_scan_cursors c JOIN first USING(height,block_hash)
		 WHERE NOT c.incident AND c.block_time >= $1 AND NOT (c.recipient=ANY(coalesce($2::text[],'{}')))
		 ORDER BY c.recipient LIMIT 256`, since, w.store.Fence.Skip())
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var selected []scanner.Cursor
		for rows.Next() {
			var c scanner.Cursor
			if err = rows.Scan(&c.Recipient, &c.Height, &c.Hash); err != nil {
				return nil, err
			}
			selected = append(selected, c)
		}
		if err = rows.Err(); err != nil {
			return nil, err
		}
		if len(selected) == 0 {
			return nil, scanner.ErrSourceHistory
		}
		cp, store.checkpoint = selected, selected
		return store, nil
	})
	s := w.recovery.Status()
	state := "checked_range"
	switch {
	case errors.Is(err, scanner.ErrSourceHistory):
		state = "history_unavailable"
	case errors.Is(err, scanner.ErrSourceHold), errors.Is(err, scanner.ErrAdmissionContradiction):
		state = "review_checkpoint"
	case errors.Is(err, scanner.ErrUnavailable), errors.Is(err, scanner.ErrSourceBehind):
		state = "source_unavailable"
	case errors.Is(err, scanner.ErrInvalid), errors.Is(err, scanner.ErrRange):
		state = "range_unverified"
	case err != nil:
		state = "unconfirmed"
	case advanced && end != head:
		state = "catching_up"
	case !advanced:
		state = "checked_anchor"
	}
	cut := end
	if err == nil && !advanced {
		cut = head
	}
	w.readyMu.Lock()
	w.recoveryReading = usdcRecoveryReading{observed: time.Now(), status: s, state: state, cohort: cp, cut: cut, floor: floor}
	w.readyMu.Unlock()
	// No endpoint, error string, project, address or payment data in logs.
	// An accepted cohort is not proof of another project's recovery or ACK.
	key := state + ":" + s.ActiveSource + ":" + s.RecoveryState + ":" + s.HeldSource
	if key != w.lastRecovery && ctx.Err() == nil {
		w.lastRecovery = key
		slog.Info("BSC USDC recovery cohort", "result", state, "source", s.ActiveSource,
			"routing", s.RecoveryState, "held", s.HeldSource, "from_height", cp[0].Height, "committed_height", end.Height)
	}
	if caughtUp != nil && err == nil && advanced && end == head && !didReconcile && reconcileErr == nil {
		*caughtUp = usdcCaughtUpForSchedule(ctx, w.store.DB, head)
	}
	return advanced, err
}

type usdcRecoveryReading struct {
	observed time.Time
	status   scanner.FailoverStatus
	state    string
	cohort   []scanner.Cursor
	cut      scanner.Header
	floor    uint64
}

// Only the current owner's durable watch and this process's last exact
// cohort can report a successful check. A lane label alone is not proof.
// Do not share the other project's held checkpoint or reason.
func (w *USDCObservationWorker) recoveryFor(address string, height uint64, hash string, stamp uint64, checked bool) string {
	w.readyMu.RLock()
	last := w.recoveryReading
	w.readyMu.RUnlock()
	if last.observed.IsZero() || time.Since(last.observed) > usdcReadyProofTTL ||
		w.recovery.Status() != last.status || w.store.Fence.Blocked(address) {
		return "verifying"
	}
	if stamp > 0 && stamp < last.floor {
		return "history_unavailable"
	}
	for _, c := range last.cohort {
		if c.Recipient != address {
			continue
		}
		switch last.state {
		case "checked_range", "checked_anchor", "catching_up":
			if active, _ := w.recovery.ColdSource(); active == nil {
				return "verifying"
			}
			if !checked || last.cut.Height != height || last.cut.Hash != hash || last.status.RecoveryState != "ready" {
				return "verifying"
			}
			if last.state == "catching_up" {
				return "catching_up"
			}
			if last.status.ActiveSource == scanner.SourceReserve {
				return "reserve_checked"
			}
			if last.status.ActiveSource == scanner.SourcePrimary {
				return "primary_checked"
			}
		case "history_unavailable", "source_unavailable", "review_checkpoint", "range_unverified", "unconfirmed":
			if c.Height == height && c.Hash == hash {
				return last.state
			}
		}
	}
	return "verifying"
}
