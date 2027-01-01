package utxo

import (
	"context"
	"errors"

	"github.com/smisla-net/huetix/backend/gateway/btcsource"
	"github.com/smisla-net/huetix/backend/gateway/ltcsource"
)

// A provider error can carry an endpoint, parameters or response text. Discard
// it at the call site. No per-rail state survives the current scan attempt.
type scanFailure struct {
	sentinel error
	code     string
}

func (f scanFailure) Error() string { return f.sentinel.Error() }
func (f scanFailure) Unwrap() error { return f.sentinel }

func rejectedRead(stage string, err error) scanFailure {
	return scanFailure{ErrChain, stage + "_" + readReason(err)}
}

func readReason(err error) string {
	switch {
	case err == nil:
		// The provider call returned, but the result failed a rail check.
		return "invalid_observation"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, btcsource.ErrPublicRateLimit), errors.Is(err, ltcsource.ErrPublicRateLimit):
		return "http_429"
	case errors.Is(err, btcsource.ErrPublicBusy), errors.Is(err, ltcsource.ErrPublicBusy):
		return "http_503"
	case errors.Is(err, ltcsource.ErrPublicPaused):
		return "retry_wait"
	case errors.Is(err, ltcsource.ErrPublicTipHeight):
		return "tip_height_disagreement"
	case errors.Is(err, ltcsource.ErrPublicTipHash):
		return "tip_hash_disagreement"
	case errors.Is(err, btcsource.ErrChainChanged), errors.Is(err, ltcsource.ErrChainChanged):
		return "chain_disagreement"
	case errors.Is(err, btcsource.ErrWrongChain), errors.Is(err, ltcsource.ErrWrongChain):
		return "wrong_network"
	case errors.Is(err, btcsource.ErrResponseLimit), errors.Is(err, ltcsource.ErrResponseLimit):
		return "response_limit"
	case errors.Is(err, btcsource.ErrInvalid), errors.Is(err, ltcsource.ErrInvalid):
		return "invalid_response"
	case errors.Is(err, btcsource.ErrPublicDisconnected):
		return "connection_interrupted"
	case errors.Is(err, btcsource.ErrUnavailable), errors.Is(err, ltcsource.ErrUnavailable):
		return "unavailable"
	case errors.Is(err, btcsource.ErrConfig), errors.Is(err, ltcsource.ErrConfig):
		return "configuration"
	default:
		return "unknown"
	}
}

// ScanFailureCode is for the operator log in Run. Never parse provider text
// or infer which of two disagreeing providers is correct.
func ScanFailureCode(err error) string {
	if failure, ok := err.(scanFailure); ok {
		return failure.code
	}
	switch {
	case errors.Is(err, ErrIncident):
		return "incident"
	case errors.Is(err, ErrStorage):
		return "storage"
	case errors.Is(err, ErrChain):
		return "verification"
	default:
		return "unknown"
	}
}
