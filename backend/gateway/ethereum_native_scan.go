package gateway

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

type ethNativeSource interface {
	Heads(context.Context) (ethsource.Heads, error)
	Header(context.Context, int64) (ethsource.Header, error)
	VerifyRecipient(context.Context, string, ethsource.Header) (bool, error)
	Scan(context.Context, ethsource.Header, ethsource.Header, int64, []string) (ethnative.Range, error)
}

func (rt *ethRuntime) runNativeScan(ctx context.Context) {
	var delay time.Duration
	for ctx.Err() == nil {
		if delay > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
		}
		bounded, stop := context.WithTimeout(ctx, 30*time.Second)
		more, e := rt.scanNativeOnce(bounded)
		stop()
		switch {
		case e != nil:
			delay = max(12*time.Second, min(60*time.Second, 2*delay), ethnative.RetryAfter(e))
			if ctx.Err() == nil {
				slog.Warn("Ethereum native watch retry", "delay", delay)
			}
		case more:
			delay = 250 * time.Millisecond
		default:
			delay = 12 * time.Second
		}
	}
}
func (rt *ethRuntime) runNativeSettlement(ctx context.Context) {
	for ctx.Err() == nil {
		bounded, stop := context.WithTimeout(ctx, 5*time.Second)
		settle := settlement.SettleEthereumNativeNext
		if rt.cfg.DelegatedSchema {
			settle = settlement.SettleEthereumNativeNextWithDelegatedIsolation
		}
		worked, e := settle(bounded, rt.db)
		stop()
		if worked && e == nil {
			continue
		}
		if e != nil && ctx.Err() == nil {
			slog.Warn("Ethereum native durable settlement unavailable")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// Kept separate from the token cursor so a native source/rate limit does not
// turn into a token observation failure. Retired/paused scopes with unresolved
// inclusion windows continue; no pass jumps a durable obligation to the tip.
const nativeOwed = `(
  ($2 AND p.current_eth_recipient=w.recipient_hex AND p.eth_callback_version IS NOT NULL AND w.native_code_checked_at IS NOT NULL)
  OR EXISTS(SELECT 1 FROM huetix_m0.orders o WHERE o.method=$1 AND o.eth_recipient_hex=w.recipient_hex
     AND o.status IN ('waiting','expired') AND (w.native_cursor_time IS NULL OR extract(epoch FROM o.expires_at)>w.native_cursor_time))
)`
const nativeWatch = ` FROM huetix_m0.eth_scan_watch w JOIN huetix_m0.eth_recipients r USING(recipient_hex)
 JOIN huetix_m0.projects p ON p.id=r.project_id WHERE w.method=$1 AND NOT w.held AND ` + nativeOwed

func (rt *ethRuntime) scanNativeOnce(ctx context.Context) (bool, error) {
	if rt.nativeSource == nil {
		return false, ethsource.ErrUnavailable
	}
	method := ethrail.Native
	issuing := rt.ordinaryNativeIssuing()
	// A failed address check leaves the watch in place but clears its proof.
	// Retry qualification even if no other address or invoice needs a scan.
	var needed bool
	e := rt.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 `+nativeWatch+`) OR
 ($2 AND EXISTS(SELECT 1 FROM huetix_m0.projects p
 LEFT JOIN huetix_m0.eth_scan_watch w ON (w.method,w.recipient_hex)=($1,p.current_eth_recipient)
 WHERE p.current_eth_recipient IS NOT NULL AND p.eth_callback_version IS NOT NULL
 AND w.held IS NOT TRUE AND w.native_code_checked_at IS NULL))`, method, issuing).Scan(&needed)
	if e != nil || !needed {
		return false, e
	}
	heads, e := rt.nativeSource.Heads(ctx)
	now := time.Now().UTC()
	if e != nil {
		rt.setVerified(method, false)
		return false, e
	}
	if heads.Finalized.Height <= 0 || heads.Latest.Height < heads.Finalized.Height || heads.Latest.Time < heads.Finalized.Time || heads.Latest.Time > now.Unix()+5 || heads.Finalized.Time > now.Unix()+5 {
		rt.setVerified(method, false)
		return false, ethsource.ErrEvidence
	}
	rt.setVerified(method, true)
	generation := rt.tokenEpoch(method)
	if issuing && now.Unix()-heads.Latest.Time <= 60 && now.Unix()-heads.Finalized.Time <= 1800 {
		if e = rt.qualifyNativeRecipients(ctx, heads, generation); e != nil {
			rt.setVerified(method, false)
			return false, e
		}
	}
	var c ethCohort
	var startTime sql.NullInt64
	e = rt.db.QueryRowContext(ctx, `SELECT cursor_height,cursor_hash,native_cursor_time `+nativeWatch+` ORDER BY attempted_at NULLS FIRST,w.recipient_hex LIMIT 1`, method, issuing).Scan(&c.height, &c.hash, &startTime)
	if errors.Is(e, sql.ErrNoRows) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	rows, e := rt.db.QueryContext(ctx, `SELECT recipient_hex FROM (SELECT w.recipient_hex `+nativeWatch+` AND (cursor_height,cursor_hash)=($3,$4) ORDER BY attempted_at NULLS FIRST,w.recipient_hex LIMIT 256)x ORDER BY recipient_hex`, method, issuing, c.height, c.hash)
	if e != nil {
		return false, e
	}
	for rows.Next() {
		var addr string
		if e = rows.Scan(&addr); e != nil {
			rows.Close()
			return false, e
		}
		c.scopes = append(c.scopes, ethScope{method, addr})
	}
	e = rows.Err()
	rows.Close()
	if e != nil || len(c.scopes) == 0 {
		return false, e
	}
	_, owners := c.columns()
	if _, e = rt.db.ExecContext(ctx, `UPDATE huetix_m0.eth_scan_watch SET attempted_at=clock_timestamp() WHERE method=$1 AND recipient_hex=ANY($2) AND (cursor_height,cursor_hash)=($3,$4)`, method, owners, c.height, c.hash); e != nil {
		return false, e
	}
	if heads.Finalized.Height < c.height {
		rt.setVerified(method, false)
		return false, ethsource.ErrEvidence
	}
	anchor := heads.Finalized
	if anchor.Height != c.height {
		anchor, e = rt.nativeSource.Header(ctx, c.height)
	}
	if e != nil {
		rt.setVerified(method, false)
		return false, e
	}
	if anchor.Height != c.height || anchor.Hash != c.hash || (startTime.Valid && anchor.Time != startTime.Int64) {
		return false, rt.hold(ctx, c)
	}
	end := ethnative.Range{End: anchor}
	if anchor.Height < heads.Finalized.Height {
		limit := min(anchor.Height+5, heads.Finalized.Height)
		for {
			end, e = rt.nativeSource.Scan(ctx, heads.Finalized, anchor, limit, owners)
			if !errors.Is(e, ethsource.ErrRangeLimit) || limit <= anchor.Height+1 {
				break
			}
			limit = anchor.Height + max(1, (limit-anchor.Height)/2)
		}
		if e != nil {
			rt.setVerified(method, false)
			return false, e
		}
		if end.End.Height != limit || end.End.Time <= anchor.Time || end.End.Time > heads.Finalized.Time {
			rt.setVerified(method, false)
			return false, ethsource.ErrEvidence
		}
	}
	e = rt.commitNativeRange(ctx, c, heads, end, generation)
	var conflict *ethIdentityConflict
	if errors.As(e, &conflict) {
		return rt.holdIdentityConflict(ctx, conflict)
	}
	return e == nil && end.End.Height < heads.Finalized.Height, e
}

func (rt *ethRuntime) qualifyNativeRecipients(ctx context.Context, h ethsource.Heads, generation string) error {
	// A watch without a successful address proof cannot issue. Registering
	// an initial snapshot does allow durable rotation of qualification attempts
	// even when a group contains old contract addresses or failed proofs.
	_, e := rt.db.ExecContext(ctx, `INSERT INTO huetix_m0.eth_scan_watch(method,recipient_hex,start_height,cursor_height,cursor_hash,native_cursor_time)
 SELECT $1,p.current_eth_recipient,$2,$2,$3,$4 FROM huetix_m0.projects p
 WHERE p.current_eth_recipient IS NOT NULL AND p.eth_callback_version IS NOT NULL
 AND NOT EXISTS(SELECT 1 FROM huetix_m0.eth_scan_watch w WHERE (w.method,w.recipient_hex)=($1,p.current_eth_recipient))
 ORDER BY p.id LIMIT 256 ON CONFLICT DO NOTHING`, ethrail.Native, h.Finalized.Height, h.Finalized.Hash, h.Finalized.Time)
	if e != nil {
		return e
	}
	rows, e := rt.db.QueryContext(ctx, `SELECT p.current_eth_recipient FROM huetix_m0.projects p JOIN huetix_m0.eth_scan_watch w ON (w.method,w.recipient_hex)=($1,p.current_eth_recipient)
 WHERE p.eth_callback_version IS NOT NULL AND NOT w.held
 AND (native_code_epoch IS DISTINCT FROM $2 OR native_code_checked_at<clock_timestamp()-interval '30 seconds')
 ORDER BY native_code_attempted_at NULLS FIRST,p.id LIMIT 8`, ethrail.Native, generation)
	if e != nil {
		return e
	}
	var addresses []string
	for rows.Next() {
		var a string
		if e = rows.Scan(&a); e != nil {
			rows.Close()
			return e
		}
		addresses = append(addresses, a)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	proofBudget, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	for _, addr := range addresses {
		if proofBudget.Err() != nil {
			break
		}
		bounded, cancel := context.WithTimeout(proofBudget, 2*time.Second)
		plain, proofErr := rt.nativeSource.VerifyRecipient(bounded, addr, h.Latest)
		cancel()
		valid := proofErr == nil && plain
		_, e = rt.db.ExecContext(ctx, `UPDATE huetix_m0.eth_scan_watch SET native_code_attempted_at=clock_timestamp(),
    native_code_checked_at=CASE WHEN $4 THEN clock_timestamp() ELSE NULL END,
    native_code_epoch=CASE WHEN $4 THEN $3 END
    WHERE method=$1 AND recipient_hex=$2 AND NOT held`, ethrail.Native, addr, generation, valid)
		if e != nil {
			return e
		}
		if errors.Is(proofErr, ethsource.ErrRateLimit) {
			return proofErr
		}
	}

	return nil
}

func (rt *ethRuntime) commitNativeRange(ctx context.Context, c ethCohort, h ethsource.Heads, result ethnative.Range, generation string) error {
	tx, e := rt.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	addresses := map[string]bool{}
	for _, s := range c.scopes {
		var ok bool
		e = tx.QueryRowContext(ctx, `SELECT NOT held AND (cursor_height,cursor_hash)=($3,$4) FROM huetix_m0.eth_scan_watch WHERE method=$1 AND recipient_hex=$2 FOR UPDATE`, ethrail.Native, s.recipient, c.height, c.hash).Scan(&ok)
		if e != nil {
			return e
		}
		if !ok {
			return errors.New("Ethereum native scope advanced")
		}
		addresses[s.recipient] = true
	}
	for _, v := range result.Events {
		if !addresses[v.To] || v.Height <= c.height || v.Height > result.End.Height || v.Time <= 0 || v.Time > result.End.Time {
			return ethsource.ErrEvidence
		}
		args := []any{v.TxHash, v.From, v.To, v.Raw, v.Height, v.Time, v.BlockHash, v.TxIndex, v.Type, v.GasLimit, v.GasUsed, string(v.Disposition), v.Reason}
		n, e := tx.ExecContext(ctx, `INSERT INTO huetix_m0.eth_native_inbox(tx_id,sender,recipient_hex,amount_raw,block_number,block_time,block_hash,tx_index,tx_type,gas_limit,gas_used,disposition,reason)
   VALUES($1,$2,$3,$4::text::numeric,$5,$6,$7,$8,$9,$10,$11,$12,$13) ON CONFLICT(tx_id) DO NOTHING`, args...)
		if e != nil {
			return e
		}
		count, e := n.RowsAffected()
		if e != nil {
			return e
		}
		if count == 0 {
			var prior string
			var same bool
			e = tx.QueryRowContext(ctx, `SELECT recipient_hex,(sender,recipient_hex,amount_raw,block_number,block_time,block_hash,tx_index,tx_type,gas_limit,gas_used,disposition,reason)=($2,$3,$4::text::numeric,$5,$6,$7,$8,$9,$10,$11,$12,$13) FROM huetix_m0.eth_native_inbox WHERE tx_id=$1`, args...).Scan(&prior, &same)
			if e != nil {
				return e
			}
			if !same {
				return &ethIdentityConflict{ethScope{ethrail.Native, v.To}, ethScope{ethrail.Native, prior}}
			}
		}
	}
	_, rs := c.columns()
	n, e := tx.ExecContext(ctx, `UPDATE huetix_m0.eth_scan_watch SET cursor_height=$3,cursor_hash=$4,native_cursor_time=$5,checked_at=clock_timestamp(),checked_epoch=$6,
 latest_height=$7,latest_time=$8,finalized_height=$9,finalized_time=$10 WHERE method=$1 AND recipient_hex=ANY($2)`, ethrail.Native, rs, result.End.Height, result.End.Hash, result.End.Time, generation, h.Latest.Height, h.Latest.Time, h.Finalized.Height, h.Finalized.Time)
	if e != nil {
		return e
	}
	count, e := n.RowsAffected()
	if e != nil {
		return e
	}
	if count != int64(len(rs)) {
		return errors.New("Ethereum native scope cardinality changed")
	}
	return tx.Commit()
}
