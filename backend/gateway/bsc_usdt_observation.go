package gateway

import (
	"context"
	"database/sql"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
)

type bscUSDTObservationBinding struct {
	address, projectVersion, recipientVersion, cursorVersion string
	cursor                                                   sql.NullInt64
	checked                                                  sql.NullBool
}

const bscUSDTObservationSQL = `
SELECT COALESCE(p.current_address,''),p.xmin::text,
       COALESCE(r.xmin::text,''),COALESCE(c.xmin::text,''),
       c.height,c.checked
FROM huetix_m0.projects p
LEFT JOIN huetix_m0.recipients r ON r.address=p.current_address AND r.project_id=p.id
LEFT JOIN huetix_m0.scan_cursors c ON c.recipient=r.address
WHERE p.id=$1`

// A published provider cooldown is not an outage for every configured
// project. Export it only for live USDT obligations on the current primary DB;
// a retired recipient still belongs to its original project.
const bscUSDTObservationCooldownSQL = bscUSDTObservationSQL + `
AND NOT pg_is_in_recovery()
AND EXISTS (
    SELECT 1 FROM huetix_m0.orders o
    JOIN huetix_m0.recipients watched ON watched.address=o.recipient AND watched.project_id=o.project_id
    WHERE o.project_id=p.id AND o.method='usdt.bep20' AND o.status IN ('waiting','expired')
)`

func bscUSDTPrimaryCooldown(st scanner.Status, now time.Time) bool {
	return st.ActiveSource == "primary" && st.RecoveryState == "cooldown" &&
		st.SourceGeneration == 0 && !st.LastPassOK && st.Error != "" &&
		!st.LastCheck.IsZero() && !st.LastCheck.After(now) &&
		now.Unix() < st.RetryAt.Unix()
}

func (w *Workers) bscUSDTObservation(ctx context.Context, project string) owner.BSCUSDTObservation {
	var unknown owner.BSCUSDTObservation
	scan := w.scanner
	if scan == nil || ctx.Err() != nil {
		return unknown
	}
	before := scan.Status()
	now := time.Now()
	cooldown := bscUSDTPrimaryCooldown(before, now)
	if !cooldown && ((before.ActiveSource != "primary" && before.ActiveSource != "reserve") ||
		before.Finalized == 0 || !scan.RecipientReadSourceReady(before) || before.LastCheck.After(now)) {
		return unknown
	}
	query := bscUSDTObservationSQL
	if cooldown {
		query = bscUSDTObservationCooldownSQL
	}
	read := func() (bscUSDTObservationBinding, error) {
		var b bscUSDTObservationBinding
		err := w.db.QueryRowContext(ctx, query, project).Scan(
			&b.address, &b.projectVersion, &b.recipientVersion, &b.cursorVersion, &b.cursor, &b.checked)
		return b, err
	}
	first, err := read()
	if err != nil || first.address == "" || first.recipientVersion == "" {
		return unknown
	}
	var ready bool
	if !cooldown {
		// Same live check as Create; no extra RPC, no write and no quote.
		ready, err = w.recipientReady(ctx, first.address)
		if err != nil {
			return unknown
		}
	}
	after, err := read()
	if err != nil || first != after || ctx.Err() != nil || scan.Status() != before {
		return unknown
	}
	if cooldown {
		sampled := time.Now()
		if !bscUSDTPrimaryCooldown(before, sampled) {
			return unknown
		}
		// This timestamp is the local read of an enforced current cooldown,
		// not the time of a new RPC response. No cursor or finalized proof.
		stamp, until := sampled.Unix(), before.RetryAt.Unix()
		return owner.BSCUSDTObservation{ObservedAt: &stamp, Address: &first.address,
			IssuancePrerequisites: &ready, SourceCooldownUntil: &until}
	}
	if !scan.RecipientReadSourceReady(before) {
		return unknown
	}
	stamp, limit := before.LastCheck.Unix(), uint64(sourceReadyLag)
	out := owner.BSCUSDTObservation{ObservedAt: &stamp, Address: &first.address, IssuancePrerequisites: &ready,
		FinalizedHeight: &before.Finalized, MaxLagBlocks: &limit}
	if first.cursor.Valid {
		out.CursorHeight = &first.cursor.Int64
	}
	if first.checked.Valid {
		out.CursorChecked = &first.checked.Bool
	}
	return out
}
