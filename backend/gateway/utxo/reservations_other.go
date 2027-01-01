//go:build !linux

package utxo

import (
	"context"
	"database/sql"
)

// Reservations requires Linux directory-relative opens and local durable storage.
type Reservations struct{}

func OpenReservations(context.Context, *sql.DB, string, string) (*Reservations, error) {
	return nil, ErrReservationsUnavailable
}

func (*Reservations) Reserve(context.Context, Invoice) error {
	return ErrReservationsUnavailable
}
