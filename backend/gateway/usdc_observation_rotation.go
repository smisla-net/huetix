package gateway

import (
	"context"
	"errors"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
)

const usdcFairReadTimeout = 75 * time.Millisecond

// usdcFairRotation is enabled only at an explicit internal constructor seam;
// there is no runtime config, stored high-water mark or second RPC lane.
type usdcFairRotation struct {
	attempts uint8
	position string
}

func (r *usdcFairRotation) due(eligible bool) bool {
	if r == nil || !eligible {
		return false
	}
	r.attempts = (r.attempts + 1) % 4
	return r.attempts == 0
}

type usdcFairPick func(context.Context, string, scanner.Header, []scanner.Cursor) (scanner.Cursor, string, error)

// choose runs only after the exact same head admission as the oldest pass.
// An optional lookup error may retain that pass, but it must not mask global
// pending-conflict saturation or an already cancelled parent operation.
func (r *usdcFairRotation) choose(ctx context.Context, head scanner.Header, oldest []scanner.Cursor, pick usdcFairPick) ([]scanner.Cursor, error) {
	if !r.due(len(oldest) != 0 && oldest[0].Height < head.Height) {
		return oldest, nil
	}
	query, done := context.WithTimeout(ctx, usdcFairReadTimeout)
	defer done()
	c, next, err := pick(query, r.position, head, oldest)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, usdcstore.ErrSettlementUnverified) {
		return nil, err
	}
	if err != nil || query.Err() != nil {
		return oldest, nil
	}
	r.position = next
	if c.Recipient == "" {
		return oldest, nil
	}
	// The actual selector has already checked this against the bounded SQL
	// row and fence. Recheck the basic range contract at the worker seam.
	if c.Recipient != next || c.Height < oldest[0].Height || c.Height >= head.Height {
		return oldest, nil
	}
	for _, current := range oldest {
		if current.Recipient == c.Recipient {
			return oldest, nil
		}
	}
	return []scanner.Cursor{c}, nil
}
