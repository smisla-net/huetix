package bnbsource

import (
	"context"
	"errors"
)

// RecoveryBoundary opens a new, wholly independent read boundary after an
// availability failure. The caller must supply the actual durable cursor and
// the last accepted finalized target, if one was accepted for the failed pass.
// Never use this to bypass a source contradiction or to authorize issuance.
func (c *Client) RecoveryBoundary(ctx context.Context, cause error, cursor Anchor, cursorTime uint64, accepted *Header) (Boundary, error) {
	if !AllowsRecovery(cause) {
		return Boundary{}, ErrUnavailable
	}
	if ctx == nil || ctx.Err() != nil {
		return Boundary{}, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, boundBudget)
	defer cancel()
	b, err := c.Bound(ctx)
	if err != nil {
		return Boundary{}, err
	}
	if err := c.CheckContinuation(ctx, b, cursor, cursorTime, accepted); err != nil {
		return Boundary{}, err
	}
	return b, nil
}

// AllowsRecovery permits a new source after a read availability failure,
// not after evidence was explicitly rejected by the verifier.
func AllowsRecovery(cause error) bool {
	return errors.Is(cause, ErrUnavailable) && !errors.Is(cause, ErrEvidence) &&
		!errors.Is(cause, ErrLimit) && !errors.Is(cause, ErrOutsideBoundary)
}

// CheckContinuation verifies that a selected lane agrees with the durable
// cursor and the last accepted finalized target available to the caller.
func (c *Client) CheckContinuation(ctx context.Context, b Boundary, cursor Anchor, cursorTime uint64, accepted *Header) error {
	if c == nil || b.owner != c || ctx == nil || ctx.Err() != nil {
		return ErrUnavailable
	}
	if cursor.Height == 0 || cursor.Hash == "" || blockHash(cursor.Hash) != cursor.Hash || cursorTime == 0 ||
		(accepted != nil && (accepted.Height < cursor.Height || accepted.Timestamp < cursorTime || accepted.Timestamp == 0 || accepted.Hash == "" || accepted.ParentHash == "" ||
			blockHash(accepted.Hash) != accepted.Hash || blockHash(accepted.ParentHash) != accepted.ParentHash ||
			(accepted.Height == cursor.Height && (accepted.Anchor() != cursor || accepted.Timestamp != cursorTime)))) {
		return refused("recovery checkpoints")
	}
	ctx, cancel := context.WithTimeout(ctx, boundBudget)
	defer cancel()
	head := b.Head()
	if head.Height < cursor.Height || head.Timestamp < cursorTime ||
		(accepted != nil && (head.Height < accepted.Height || head.Timestamp < accepted.Timestamp)) {
		return ErrOutsideBoundary
	}
	at := func(height uint64) (Header, error) {
		if height == head.Height {
			return head, nil
		}
		return c.header(ctx, numberedTag(height))
	}
	seen, err := at(cursor.Height)
	if err != nil {
		return err
	}
	if seen.Anchor() != cursor || seen.Timestamp != cursorTime {
		return refused("reserve does not match durable cursor")
	}
	if accepted != nil && accepted.Height != cursor.Height {
		target, err := at(accepted.Height)
		if err != nil {
			return err
		}
		if target != *accepted {
			return refused("reserve does not match accepted finalized target")
		}
	}
	return nil
}

// CheckFinalizedHeader compares the entire header at a numbered point
// inside this client's pinned finalized window. It does not trust the
// endpoint's returned hash as a substitute for matching the other fields.
func (c *Client) CheckFinalizedHeader(ctx context.Context, b Boundary, expected Header) error {
	if c == nil || b.owner != c || ctx == nil || ctx.Err() != nil {
		return ErrUnavailable
	}
	if expected.Height == 0 || expected.Timestamp == 0 ||
		expected.Hash == "" || blockHash(expected.Hash) != expected.Hash ||
		expected.ParentHash == "" || blockHash(expected.ParentHash) != expected.ParentHash {
		return refused("expected finalized header")
	}
	if expected.Height > b.head.Height || expected.Timestamp > b.head.Timestamp {
		return ErrOutsideBoundary
	}
	ctx, cancel := context.WithTimeout(ctx, boundBudget)
	defer cancel()
	got := b.head
	if expected.Height != b.head.Height {
		h, err := c.header(ctx, numberedTag(expected.Height))
		if err != nil {
			return err
		}
		got = h
	}
	if got != expected {
		return refused("exact common finalized header")
	}
	return nil
}
