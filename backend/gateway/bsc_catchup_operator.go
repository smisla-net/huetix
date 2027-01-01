package gateway

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
)

const (
	catchUpArmName          = "arm"
	catchUpReportName       = "report"
	catchUpUsedName         = "used"
	catchUpOperatorDuration = time.Hour
	catchUpWireLimit        = 4096 // Linux PIPE_BUF; write at most one atomic record.
)

type catchUpArmFunc func() (<-chan scanner.CatchUpDiagnosticReport, bool)

// RunBSCCatchUpOperator serves one optional private operator capture. It waits
// for explicit local arming and does not affect ordinary worker lifecycle.
func (w *Workers) RunBSCCatchUpOperator(ctx context.Context, directory string) {
	if directory == "" || w == nil || w.scanner == nil || ctx.Err() != nil {
		return
	}
	runBSCCatchUpOperator(ctx, directory, w.scanner.ArmCatchUpDiagnostic)
}

func catchUpDirectoryOK(path string) bool {
	return path != "/" && len(path) <= 512 && filepath.IsAbs(path) &&
		filepath.Clean(path) == path && !strings.ContainsAny(path, "\x00\r\n")
}

// Re-project the scanner report into a fixed envelope. Refuse an unknown
// status rather than exposing its contents through the private sink.
func catchUpWire(r scanner.CatchUpDiagnosticReport) []byte {
	if len(r.Passes) > 10 || (r.Completion == "limit" && len(r.Passes) != 10) ||
		(r.Completion != "limit" && r.Completion != "deadline") {
		return nil
	}
	budget := 30 * time.Second
	for _, pass := range r.Passes {
		if pass.Elapsed < 0 || pass.Elapsed > budget ||
			pass.RPCElapsed < 0 || pass.RPCElapsed > pass.Elapsed ||
			pass.CommitRangeElapsed < 0 || pass.CommitRangeElapsed > pass.Elapsed-pass.RPCElapsed ||
			pass.OtherElapsed != pass.Elapsed-pass.RPCElapsed-pass.CommitRangeElapsed ||
			pass.RangeHalves < 0 || pass.GroupHalves < 0 || pass.RPCCalls < 0 {
			return nil
		}
		budget -= pass.Elapsed
		switch pass.Outcome {
		case "advanced", "no_progress", "throttled", "range", "source_history",
			"source_behind", "admission_contradiction", "source_hold", "finality",
			"invalid", "unavailable", "stale", "cancelled", "other":
		default:
			return nil
		}
	}
	if r.Passes == nil {
		r.Passes = []scanner.CatchUpPassDiagnostic{}
	}
	raw, err := json.Marshal(struct {
		Schema       string                          `json:"schema"`
		DurationUnit string                          `json:"duration_unit"`
		Completion   string                          `json:"completion"`
		Passes       []scanner.CatchUpPassDiagnostic `json:"passes"`
	}{"huetix-bsc-catch-up-v1", "ns", r.Completion, r.Passes})
	if err != nil || len(raw) >= catchUpWireLimit {
		return nil
	}
	return append(raw, '\n')
}
