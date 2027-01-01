package scanner

import (
	"errors"
	"time"
)

// EndpointRetryDelay exposes the same bounded and sanitized provider pacing to separately integrated asset workers.
func EndpointRetryDelay(err error, attempt uint) (time.Duration, bool) {
	return providerRetryDelay(err, attempt)
}

// ObservationOutcome reports only fixed labels and cooldown metadata. The
// scheduler still owns the actual delay, including the minimum poll interval.
func ObservationOutcome(advanced bool, err error) (state string, explicit, http429 bool) {
	var cooldown *rpcCooldownError
	if errors.As(err, &cooldown) {
		return "throttled", cooldown.explicit, cooldown.http429
	}
	return diagnosticOutcome(advanced, err), false, false
}
