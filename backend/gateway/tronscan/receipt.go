package tronscan

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"

	"github.com/smisla-net/huetix/backend/gateway/tron"
)

var canonHash = regexp.MustCompile("^[0-9a-f]{64}$")
var canonAddr = regexp.MustCompile("^41[0-9a-f]{40}$")
var canonAmount = regexp.MustCompile("^[1-9][0-9]{0,77}$")
var errFacts = errors.New("TRON immutable verification conflict")

// Each job carries a set of logical intervals. Candidates from min=L-1 or
// max=U are never admitted based on the indexer's timestamp; only the actual
// receiving receipt may move into the inbox.
func (w *Worker) processReceipt(ctx context.Context, c *claim, h tron.Header) error {
	res, e := w.Source.Resolve(ctx, c.m, c.a, c.tx, h)
	if e != nil {
		if errors.Is(e, tron.ErrConflict) {
			return w.hold(ctx, c, "receipt_source_conflict")
		}
		reason := "receipt_unavailable"
		if errors.Is(e, tron.ErrPending) {
			reason = "receipt_pending"
		}
		return w.sourceFailure(ctx, c, reason, e, false)
	}
	if (len(res.Events) == 0) != (res.Reason != "") || len(res.Reason) > 128 {
		return w.hold(ctx, c, "invalid_resolution")
	}
	// Do not store remote execution error strings. The provider produces bounded
	// classifier codes only, never arbitrary URLs, response bytes or headers.
	if res.Reason != "" && strings.IndexFunc(res.Reason, func(r rune) bool { return !(r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z') }) >= 0 {
		return w.hold(ctx, c, "invalid_resolution_reason")
	}
	sort.Slice(res.Events, func(i, j int) bool { return res.Events[i].Index < res.Events[j].Index })
	var ms, height int64
	var blk string
	for i, v := range res.Events {
		if v.Network != "tron-mainnet" || v.Method != c.m || v.TxID != c.tx || !canonHash.MatchString(v.TxID) || v.To != c.a || !canonAddr.MatchString(v.From) || v.From == v.To || !canonAmount.MatchString(v.AmountRaw) || !canonHash.MatchString(v.BlockID) || v.TimeMS <= 0 || v.TimeMS > h.TimeMS || v.BlockNumber <= 0 || v.BlockNumber > h.Number || v.Index < 0 ||
			(c.m == "usdt.trc20" && v.Kind != "trc20_log") || (c.m == "tron.trx" && (v.Kind != "native_transfer" || v.Index != 0)) ||
			(i > 0 && (res.Events[i-1].Index == v.Index || ms != v.TimeMS || height != v.BlockNumber || blk != v.BlockID)) ||
			(v.BlockNumber == h.Number && (v.BlockID != h.ID || v.TimeMS != h.TimeMS)) {
			return w.hold(ctx, c, "invalid_receiving_facts")
		}
		ms, height, blk = v.TimeMS, v.BlockNumber, v.BlockID
	}
	// Domain-stable hash includes all absolute event positions for this recipient.
	// A provider that later drops/adds a log cannot rewrite prior paid history.
	wire, e := json.Marshal(struct {
		Reason string
		Events []tron.Event
	}{res.Reason, res.Events})
	if e != nil {
		return e
	}
	dig := sha256.Sum256(wire)
	e = w.transaction(ctx, c, func(t *sql.Tx) error {
		var matches, consistent bool
		e := t.QueryRowContext(ctx, `SELECT windows @> $4::bigint, result_hash IS NULL OR result_hash=$5
   FROM huetix_m0.tron_receipt_jobs WHERE method=$1 AND recipient_hex=$2 AND tx_id=$3 FOR UPDATE`, c.m, c.a, c.tx, ms, dig[:]).Scan(&matches, &consistent)
		if e != nil {
			return e
		}
		if !consistent {
			return errFacts
		}
		state, reason := "verified", ""
		switch {
		case len(res.Events) == 0:
			state, reason = "ignored", res.Reason
		case height <= c.start:
			state, reason = "boundary", "before_watch"
		case !matches:
			state, reason = "outside", "outside_window"
		}
		if state == "verified" {
			for _, v := range res.Events {
				_, e = t.ExecContext(ctx, `INSERT INTO huetix_m0.tron_inbox(network,tx_id,event_kind,event_index,method,recipient_hex,sender_hex,amount_raw,block_number,block_id,block_time_ms,source_profile)
    VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,'trongrid-account-solidified-v1') ON CONFLICT DO NOTHING`, v.Network, v.TxID, v.Kind, v.Index, v.Method, v.To, v.From, v.AmountRaw, v.BlockNumber, v.BlockID, v.TimeMS)
				if e != nil {
					return e
				}
				var same bool
				var priorMethod, priorRecipient string
				e = t.QueryRowContext(ctx, `SELECT (method=$5 AND recipient_hex=$6 AND sender_hex=$7 AND amount_raw=$8::numeric AND block_number=$9 AND block_id=$10 AND block_time_ms=$11 AND source_profile='trongrid-account-solidified-v1'),method,recipient_hex
    FROM huetix_m0.tron_inbox WHERE network=$1 AND tx_id=$2 AND event_kind=$3 AND event_index=$4`, v.Network, v.TxID, v.Kind, v.Index, v.Method, v.To, v.From, v.AmountRaw, v.BlockNumber, v.BlockID, v.TimeMS).Scan(&same, &priorMethod, &priorRecipient)
				if e != nil {
					return e
				}
				if !same {
					return &crossFacts{priorMethod, priorRecipient}
				}
			}
		}
		_, e = t.ExecContext(ctx, `UPDATE huetix_m0.tron_receipt_jobs SET state=$4,reason=$5,checked_at=clock_timestamp(),check_time_ms=NULLIF($6::bigint,0),result_hash=$7,attempts=0,last_error='' WHERE method=$1 AND recipient_hex=$2 AND tx_id=$3`, c.m, c.a, c.tx, state, reason, ms, dig[:])
		return e
	})
	var cross *crossFacts
	if errors.As(e, &cross) {
		return w.holdBoth(ctx, c, cross)
	}
	if errors.Is(e, errFacts) {
		return w.hold(ctx, c, "immutable_receipt_conflict")
	}
	return e
}
