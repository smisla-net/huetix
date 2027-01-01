package database

import (
	"context"
	"errors"
	"net"

	"github.com/jackc/pgx/v5/pgconn"
)

// ProbeErrorKind returns only an allowlisted class of a PostgreSQL probe
// failure. Never print the original error: it can include connection details.
// This does not identify which part of a pooled or multi-target probe failed.
func ProbeErrorKind(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg != nil {
		if pg.Code == "28000" || pg.Code == "28P01" {
			return "auth"
		}
		return "postgres"
	}
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	var timeout net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
		return "timeout"
	}
	var op *net.OpError
	var dns *net.DNSError
	if errors.As(err, &op) || errors.As(err, &dns) {
		return "network"
	}
	// pgx's stdlib Pinger discards the underlying failure as ErrBadConn.
	return "unknown"
}
