package bnbsource

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

const (
	MaxCoverageWindow = 4
	workspaceBlockRPS = 8
	scanSeconds       = 15
	drainSeconds      = 3

	// WorkspaceScanBudget includes verification, ordered commits and the final drain.
	WorkspaceScanBudget = scanSeconds * time.Second
	// WorkspaceDrainBudget reserves time to finish the reads already in flight.
	WorkspaceDrainBudget = drainSeconds * time.Second
	// MaxWorkspacePass bounds the reads admitted before drain. Pinning the
	// boundary takes three paced calls. Each height needs a full block and
	// an independent transaction count. The deadline can stop refill earlier.
	MaxWorkspacePass = ((scanSeconds-drainSeconds)*workspaceBlockRPS - 3) / 2
)

// ReadWindow runs a bounded group of ordinary verifications on one pinned
// source. RPC must support concurrent calls. Only a contiguous, fully verified
// prefix, starting at previous, can escape the group. An error with a nonempty
// prefix means the caller may commit that prefix but must stop and reopen
// from its last durable block; nothing past the first failure is returned.
// The method never writes, changes provider, or bypasses the stock verifier.
func (c *Client) ReadWindow(ctx context.Context, bound Boundary, previous Anchor, previousTime uint64, watched []string, width int) ([]CoveredBlock, error) {
	if c == nil || c.rpc == nil || ctx == nil || bound.owner != c || previous.Height >= bound.head.Height ||
		width < 1 || width > MaxCoverageWindow || uint64(width) > bound.head.Height-previous.Height {
		return nil, ErrOutsideBoundary
	}
	if h := blockHash(previous.Hash); h == "" || h != previous.Hash || previousTime == 0 {
		return nil, refused("coverage window anchor")
	}
	if ctx.Err() != nil {
		return nil, ErrUnavailable
	}

	ctx, cancel := context.WithTimeout(ctx, blockBudget)
	defer cancel()
	watches := append([]string(nil), watched...)
	type result struct {
		block CoveredBlock
		err   error
	}
	results := make([]result, width)
	var group sync.WaitGroup
	for i := range results {
		group.Go(func() {
			results[i].block, results[i].err = c.readHeight(ctx, bound, previous, previous.Height+uint64(i)+1, watches)
		})
	}
	group.Wait()
	if ctx.Err() != nil {
		return nil, ErrUnavailable
	}
	prefix := make([]CoveredBlock, 0, width)
	for _, r := range results {
		if r.err != nil {
			return prefix, r.err
		}
		h := r.block.Header
		if h.Height != previous.Height+1 || h.ParentHash != previous.Hash || h.Timestamp < previousTime {
			return prefix, refused("coverage window parent or time")
		}
		prefix = append(prefix, r.block)
		previous, previousTime = h.Anchor(), h.Timestamp
	}
	return prefix, nil
}

// A full block is independent of its predecessor only for the RPC work.
// A provisional parent never suffices to publish or persist the result.
func (c *Client) readHeight(ctx context.Context, bound Boundary, start Anchor, height uint64, watched []string) (CoveredBlock, error) {
	raw, err := c.call(ctx, "eth_getBlockByNumber", numberedTag(height), true)
	if err != nil {
		return CoveredBlock{}, err
	}
	h, err := parseHeader(raw)
	if err != nil || h.Height != height {
		return CoveredBlock{}, refused("coverage window numbered height")
	}
	parent := Anchor{Height: height - 1, Hash: h.ParentHash}
	if height == start.Height+1 {
		parent = start
	}
	return c.readBlock(ctx, bound, parent, watched, raw)
}

// WalkWorkspace keeps at most four heights beyond the durable cursor in
// flight, including completed reads. commit must persist the next block and
// recheck the watch generation before returning. False stops refilling and
// drains the admitted prefix. An error discards the remaining reads.
func (c *Client) WalkWorkspace(ctx context.Context, bound Boundary, start Anchor, stamp uint64, watched []string,
	limit uint64, commit func(CoveredBlock) (bool, error)) error {
	if c == nil || c.rpc == nil || !c.sharedGross || ctx == nil || bound.owner != c || start.Height >= bound.head.Height ||
		limit == 0 || limit > MaxWorkspacePass || limit > bound.head.Height-start.Height || commit == nil {
		return ErrOutsideBoundary
	}
	if h := blockHash(start.Hash); h == "" || h != start.Hash || stamp == 0 {
		return refused("coverage window anchor")
	}
	if ctx.Err() != nil {
		return ErrUnavailable
	}
	reads, cancel := context.WithTimeout(ctx, blockBudget)
	var group sync.WaitGroup
	defer func() { cancel(); group.Wait() }()
	watches := append([]string(nil), watched...)
	type result struct {
		block CoveredBlock
		err   error
	}
	var slots [MaxCoverageWindow]chan result
	var failed atomic.Bool
	launch := func(i uint64) {
		ch := make(chan result, 1)
		slots[i%MaxCoverageWindow] = ch
		group.Go(func() {
			b, err := c.readHeight(reads, bound, start, start.Height+i+1, watches)
			if err != nil {
				failed.Store(true)
			}
			ch <- result{b, err}
		})
	}
	n := min(limit, MaxCoverageWindow)
	for i := range n {
		launch(i)
	}
	previous := start
	refill := true
	for i := uint64(0); i < n; i++ {
		r := <-slots[i%MaxCoverageWindow]
		if reads.Err() != nil {
			return ErrUnavailable
		}
		if r.err != nil {
			return r.err
		}
		h := r.block.Header
		if h.Height != previous.Height+1 || h.ParentHash != previous.Hash || h.Timestamp < stamp {
			return refused("coverage window parent or time")
		}
		more, err := commit(r.block)
		if err != nil {
			return err
		}
		previous, stamp = h.Anchor(), h.Timestamp
		refill = refill && more
		if refill && n < limit && !failed.Load() && reads.Err() == nil {
			launch(n)
			n++
		}
	}
	if reads.Err() != nil {
		return ErrUnavailable
	}
	return nil
}
