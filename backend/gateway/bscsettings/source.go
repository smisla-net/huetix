package bscsettings

import (
	"context"
	"sync"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
)

// Reject a replacement contradicting saved scanning history before allowing
// it near any of the workers. The actual scanners still verify their own
// advancing boundaries and chain identity. No SQL locks over network I/O.
func (s *Store) VerifyReplacement(parent context.Context, endpoint string) error {
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, `SELECT height,block_hash FROM huetix_m0.scan_cursors WHERE height>0
 UNION SELECT height,block_hash FROM huetix_m0.usdc_scan_cursors
 UNION SELECT height,block_hash FROM huetix_m0.bnb_scan_state ORDER BY height DESC`)
	if err != nil {
		return ErrUnavailable
	}
	defer rows.Close()
	var anchors []scanner.Header
	for rows.Next() {
		var h scanner.Header
		if rows.Scan(&h.Height, &h.Hash) != nil {
			return ErrUnavailable
		}
		anchors = append(anchors, h)
	}
	if rows.Err() != nil {
		return ErrUnavailable
	}
	if len(anchors) == 0 {
		return nil
	}
	rpc, err := scanner.NewWorkspaceHTTP(endpoint, 1000)
	if err != nil {
		return ErrInvalid
	}
	defer rpc.Close()
	head, err := rpc.Finalized(ctx)
	if err != nil || head.Height < anchors[0].Height || time.Since(time.Unix(int64(head.Time), 0)) > time.Minute || time.Until(time.Unix(int64(head.Time), 0)) > 10*time.Second {
		return ErrUnavailable
	}
	// Most projects share a height. Bound both the wall time and parallel
	// provider requests when recovering a mix of old and current cursors.
	var wg sync.WaitGroup
	width := min(4, len(anchors))
	for lane := range width {
		wg.Go(func() {
			for i := lane; i < len(anchors) && ctx.Err() == nil; i += width {
				a := anchors[i]
				h, err := rpc.Header(ctx, a.Height)
				if err != nil || h.Hash != a.Hash || h.Height != a.Height {
					cancel()
					return
				}
			}
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return ErrUnavailable
	}
	return nil
}
