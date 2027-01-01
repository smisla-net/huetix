package usdcstore

import (
	"context"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
)

const usdcFairPage = 64

type fairWatch struct {
	cursor   scanner.Cursor
	incident bool
}

// SelectFairObservation is an optional read-only alternate for one ordinary
// observation attempt. It can return one existing watch, never a new cursor,
// hint or issuance proof. The caller still performs the normal verified scan
// and exact CAS. Position is a process-local keyset, never a durable watermark.
func (s Store) SelectFairObservation(ctx context.Context, position string, head scanner.Header, oldest []scanner.Cursor) (scanner.Cursor, string, error) {
	if s.DB == nil || ctx == nil || !header(head) || len(oldest) == 0 || len(oldest) > 256 ||
		oldest[0].Height >= head.Height || (position != "" && !nonzero(position, 20)) {
		return scanner.Cursor{}, position, scanner.ErrCursor
	}
	if s.Fence.full() {
		return scanner.Cursor{}, position, ErrSettlementUnverified
	}
	exclude := make(map[string]struct{}, len(oldest))
	for _, c := range oldest {
		if !nonzero(c.Recipient, 20) || !nonzero(c.Hash, 32) ||
			c.Height != oldest[0].Height || c.Hash != oldest[0].Hash {
			return scanner.Cursor{}, position, scanner.ErrCursor
		}
		exclude[c.Recipient] = struct{}{}
	}
	// Both keyset slices have a bound before any eligibility filtering. Read
	// at most one bounded page in circular order; incident/future/blocked
	// runs cannot force a walk to the next eligible row in one attempt.
	rows, err := s.DB.QueryContext(ctx, `WITH later AS MATERIALIZED (
 SELECT recipient,height,block_hash,incident FROM huetix_m0.usdc_scan_cursors
 WHERE recipient>$1 ORDER BY recipient LIMIT $2
), earlier AS MATERIALIZED (
 SELECT recipient,height,block_hash,incident FROM huetix_m0.usdc_scan_cursors
 WHERE recipient<=$1 ORDER BY recipient LIMIT $2
)
SELECT recipient,height,block_hash,incident FROM (
 SELECT recipient,height,block_hash,incident,false AS wrapped FROM later
 UNION ALL
 SELECT recipient,height,block_hash,incident,true AS wrapped FROM earlier
) AS ring ORDER BY wrapped,recipient LIMIT $2`, position, usdcFairPage)
	if err != nil {
		return scanner.Cursor{}, position, err
	}
	defer rows.Close()
	page := make([]fairWatch, 0, usdcFairPage)
	for rows.Next() {
		var candidate fairWatch
		c := &candidate.cursor
		if err := rows.Scan(&c.Recipient, &c.Height, &c.Hash, &candidate.incident); err != nil {
			return scanner.Cursor{}, position, err
		}
		if len(page) == usdcFairPage || !nonzero(c.Recipient, 20) || !nonzero(c.Hash, 32) {
			return scanner.Cursor{}, position, scanner.ErrCursor
		}
		page = append(page, candidate)
	}
	if err := rows.Err(); err != nil {
		return scanner.Cursor{}, position, err
	}
	if err := ctx.Err(); err != nil {
		return scanner.Cursor{}, position, err
	}
	if s.Fence.full() {
		return scanner.Cursor{}, position, ErrSettlementUnverified
	}
	c, next := selectFairPage(position, head.Height, oldest[0].Height, exclude, page, s.Fence.Blocked)
	return c, next, nil
}

func selectFairPage(position string, head, floor uint64, oldest map[string]struct{}, page []fairWatch, blocked func(string) bool) (scanner.Cursor, string) {
	for _, row := range page {
		c := row.cursor
		position = c.Recipient
		_, selected := oldest[c.Recipient]
		// Do not act on debt older than the admitted oldest snapshot, or
		// attempt a no-op/future checkpoint. Old/disabled obligations keep
		// eligibility: neither current project address nor issuance is read.
		if !selected && !row.incident && c.Height >= floor && c.Height < head && !blocked(c.Recipient) {
			return c, position
		}
	}
	// Advance past examined rows even if none was eligible, otherwise the
	// same page of skipped watches could starve the rest of the ring.
	return scanner.Cursor{}, position
}
