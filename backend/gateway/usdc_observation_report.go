package gateway

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

// Owned by a single Workspace observation loop. Advancing a historical
// range does not establish that a project can issue an invoice.
type usdcObservationLog struct {
	nextProgress, nextFailure time.Time
}

func (l *usdcObservationLog) emit(now time.Time, log *slog.Logger, advanced bool, err error, delay time.Duration) {
	if err == nil && !advanced {
		return // no watch, or already at the pinned head
	}
	next, level := &l.nextProgress, slog.LevelInfo
	if err != nil {
		next, level = &l.nextFailure, slog.LevelWarn
	}
	// A long sleep can be the last observable event for hours. Report it
	// even when a shorter failure was logged in the same minute.
	if now.Before(*next) && delay < time.Minute {
		return
	}
	*next = now.Add(time.Minute)
	state, explicit, http429 := scanner.ObservationOutcome(advanced, err)
	var pending *usdcstore.PendingCanonicalConflict
	switch {
	case errors.Is(err, errUSDCHeadNotFresh):
		state = "head_not_fresh"
	case errors.Is(err, errUSDCDurableHold):
		state = "held"
	case errors.As(err, &pending):
		state = "hold_pending"
	}
	log.LogAttrs(context.Background(), level, "BSC USDC observation",
		slog.String("state", state), slog.Int64("delay_ms", delay.Milliseconds()),
		slog.Bool("explicit_retry_after", explicit), slog.Bool("http_429", http429))
}
