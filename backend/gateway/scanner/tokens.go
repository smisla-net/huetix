package scanner

import (
	"context"
	"fmt"
	"strings"
)

// USDC is Binance-Peg USDC on BSC mainnet (18 decimals), not a Circle
// contract from another network. USDT and USDC contracts are compile-time
// policy; providers and account metadata cannot choose a token.
const USDC = "0x8ac76a51cc950d9822d68b83fe1ad97b32cd580d"

type TokenScope uint8

const (
	USDTOnly TokenScope = iota
	USDCOnly
	USDTAndUSDC
)

// TokenLogSource performs a complete pinned range read for the requested
// scope or returns no rows and an error. It does not fall back to USDT.
type TokenLogSource interface {
	LogsForTokens(ctx context.Context, from, to uint64, addresses []string, scope TokenScope) ([]Log, error)
}

// TokenScopeStore opts a durable lane into the exact group whose events and
// coverage it commits together. The stock USDT store need not implement this
// interface; extending a source alone must never advance that store for USDC.
type TokenScopeStore interface {
	SupportsTokenScope(scope TokenScope) bool
}

// TokenAdmissionStore is the portable commit path for an explicitly scoped
// lane during primary/reserve qualification. Contradictory candidate
// evidence must roll back the whole range rather than writing an incident.
type TokenAdmissionStore interface {
	TokenScopeStore
	CommitTokenAdmissionRange(context.Context, []Cursor, Header, []Event) error
}

func (s TokenScope) allows(contract string) bool {
	switch s {
	case USDTOnly:
		return contract == USDT
	case USDCOnly:
		return contract == USDC
	case USDTAndUSDC:
		return contract == USDT || contract == USDC
	}
	return false
}

func checkTokenScope(scope TokenScope, source Source, store Store) error {
	if scope == USDTOnly {
		return nil
	}
	if scope != USDCOnly && scope != USDTAndUSDC {
		return fmt.Errorf("%w: unknown token scope", ErrCursor)
	}
	if _, ok := source.(TokenLogSource); !ok {
		return fmt.Errorf("%w: selected source lacks token scope", ErrCursor)
	}
	if durable, ok := store.(TokenScopeStore); !ok || !durable.SupportsTokenScope(scope) {
		return fmt.Errorf("%w: selected store lacks durable token scope", ErrCursor)
	}
	return nil
}

func (s *Scanner) logs(ctx context.Context, from, to uint64, addresses []string) ([]Log, error) {
	if s.TokenScope == USDTOnly {
		return s.Source.Logs(ctx, from, to, addresses)
	}
	source, ok := s.Source.(TokenLogSource)
	if !ok {
		return nil, ErrCursor
	}
	return source.LogsForTokens(ctx, from, to, addresses, s.TokenScope)
}

func (h *HTTP) LogsForTokens(ctx context.Context, from, to uint64, addresses []string, scope TokenScope) ([]Log, error) {
	if scope == USDTOnly {
		return h.Logs(ctx, from, to, addresses)
	}
	if scope != USDCOnly && scope != USDTAndUSDC {
		return nil, ErrInvalid
	}
	// Exact contract per request works with providers that don't qualify a
	// multi-address filter. Both use the same HTTP client, recipient filter
	// and numeric range. Discard the entire prefix if either coverage fails.
	out := []Log{}
	for _, contract := range []string{USDT, USDC} {
		if !scope.allows(contract) {
			continue
		}
		rows, err := readLogsForContract(ctx, from, to, addresses, contract, h.maxLogs, h.call)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if !strings.EqualFold(row.Address, contract) {
				return nil, ErrInvalid
			}
		}
		if len(rows) >= h.maxLogs-len(out) {
			return nil, ErrRange
		}
		out = append(out, rows...)
	}
	return out, nil
}

var _ TokenLogSource = (*HTTP)(nil)
