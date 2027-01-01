package gateway

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

var errEthContradiction = errors.New("contradictory finalized Ethereum evidence")

type ethScope struct{ method, recipient string }

type ethIdentityConflict struct{ observed, persisted ethScope }

func (e *ethIdentityConflict) Error() string { return errEthContradiction.Error() }
func (e *ethIdentityConflict) Unwrap() error { return errEthContradiction }

func (rt *ethRuntime) invalidateMethod(method string) {
	rt.setVerified(method, false)
	delete(rt.checked, method)
	rt.retry[method] = time.Now().Add(12 * time.Second)
}
func (rt *ethRuntime) invalidateEvidence(methods []string, err error) {
	if !errors.Is(err, ethsource.ErrEvidence) {
		return
	}
	for _, m := range methods {
		rt.invalidateMethod(m)
	}
}

type ethCohort struct {
	height     int64
	hash       string
	scopes     []ethScope
	recipients []string // Old E2 test fixtures use a USDT-only cohort shorthand.
}

func (c ethCohort) keys() []ethScope {
	if len(c.scopes) > 0 {
		return c.scopes
	}
	s := make([]ethScope, 0, len(c.recipients))
	for _, r := range c.recipients {
		s = append(s, ethScope{ethrail.USDT, r})
	}
	return s
}
func (c ethCohort) columns() ([]string, []string) {
	s := c.keys()
	m, r := make([]string, 0, len(s)), make([]string, 0, len(s))
	for _, v := range s {
		m = append(m, v.method)
		r = append(r, v.recipient)
	}
	return m, r
}

const ethWaiters = `EXISTS(SELECT 1 FROM huetix_m0.eth_scan_watch WHERE method=$1 AND NOT held)
 OR ($2 AND EXISTS(SELECT 1 FROM huetix_m0.projects p WHERE p.current_eth_recipient IS NOT NULL AND p.eth_callback_version IS NOT NULL AND NOT EXISTS(
 SELECT 1 FROM huetix_m0.eth_scan_watch w WHERE w.method=$1 AND w.recipient_hex=p.current_eth_recipient)))`

func (rt *ethRuntime) setVerified(method string, verified bool) {
	rt.qualificationMu.Lock()
	defer rt.qualificationMu.Unlock()
	if rt.qualified == nil {
		rt.qualified = map[string]string{}
	}
	if !verified {
		delete(rt.qualified, method)
		return
	}
	// Metadata verification after an incident creates a new local generation.
	// Old DB stamps do not become ready again until this exact watch commits a
	// coherent coverage observation under that generation.
	if rt.qualified[method] == "" {
		rt.qualified[method] = rt.epoch + ":" + rand.Text()
	}
}

// revokeTokenReadiness retracts all affected token generations together.
// Saved scan coverage and native qualification are not changed here.
func (rt *ethRuntime) revokeTokenReadiness(methods []string) {
	rt.qualificationMu.Lock()
	defer rt.qualificationMu.Unlock()
	for _, method := range methods {
		delete(rt.qualified, method)
	}
}

func (rt *ethRuntime) scanOnce(ctx context.Context) (bool, error) {
	if rt.source == nil {
		return false, ethsource.ErrUnavailable
	}
	methods := []string{ethrail.USDT}
	if rt.cfg.USDC {
		methods = append(methods, ethrail.USDC)
	}
	now := time.Now().UTC()
	if rt.checked == nil {
		rt.checked = map[string]time.Time{}
		rt.retry = map[string]time.Time{}
	}
	var allowed []string
	var lastError error
	for _, method := range methods {
		var needed bool
		if e := rt.db.QueryRowContext(ctx, `SELECT `+ethWaiters, method, rt.issuing(method)).Scan(&needed); e != nil {
			return false, e
		}
		if !needed || now.Before(rt.retry[method]) {
			continue
		}
		if now.Sub(rt.checked[method]) > 5*time.Minute {
			token, _ := ethrail.Lookup(method)
			qctx, cancel := context.WithTimeout(ctx, 6*time.Second)
			e := rt.source.VerifyToken(qctx, token.Contract)
			cancel()
			if e != nil {
				rt.setVerified(method, false)
				lastError = e
				rt.retry[method] = now.Add(max(12*time.Second, ethsource.RetryAfter(e)))
				if errors.Is(e, ethsource.ErrRateLimit) {
					return false, e
				}
				continue
			}
			rt.checked[method] = now
		}
		allowed = append(allowed, method)
	}
	if len(allowed) == 0 {
		return false, lastError
	}
	heads, e := rt.source.Heads(ctx)
	if e != nil {
		if errors.Is(e, ethsource.ErrEvidence) {
			rt.invalidateEvidence(allowed, e)
		} else {
			// A failed shared head read retracts issuance for every method
			// using this pass. Preserve metadata and retry policy; no watch
			// or stored cursor moves on this path.
			rt.revokeTokenReadiness(allowed)
		}
		return false, e
	}
	if heads.Latest.Height < heads.Finalized.Height || heads.Latest.Time < heads.Finalized.Time || heads.Latest.Time > now.Unix()+5 || heads.Finalized.Time > now.Unix()+5 {
		rt.invalidateEvidence(allowed, ethsource.ErrEvidence)
		return false, ethsource.ErrEvidence
	}
	// A consistent response from a lagging replica can still be behind a
	// different watch than the next scheduling cohort. Check all active
	// token watches before creating or certifying any readiness generation.
	var regressed bool
	guard, cancel := context.WithTimeout(ctx, 2*time.Second)
	e = rt.db.QueryRowContext(guard, `SELECT EXISTS(SELECT 1 FROM huetix_m0.eth_scan_watch
 WHERE method=ANY($1) AND NOT held AND cursor_height>$2)`, allowed, heads.Finalized.Height).Scan(&regressed)
	cancel()
	if e != nil || regressed {
		rt.revokeTokenReadiness(allowed)
		if e != nil {
			return false, e
		}
	}
	if !regressed {
		// Existing watches keep their cursor. A new generation only becomes
		// ready for a watch after committing its own validated coverage.
		for _, method := range allowed {
			rt.setVerified(method, true)
			if rt.issuing(method) && now.Unix()-heads.Latest.Time <= 60 && now.Unix()-heads.Finalized.Time <= 1800 {
				_, e = rt.db.ExecContext(ctx, `INSERT INTO huetix_m0.eth_scan_watch(method,recipient_hex,start_height,cursor_height,cursor_hash)
    SELECT $1,p.current_eth_recipient,$2,$2,$3 FROM huetix_m0.projects p
    WHERE p.current_eth_recipient IS NOT NULL AND p.eth_callback_version IS NOT NULL
    AND NOT EXISTS(SELECT 1 FROM huetix_m0.eth_scan_watch w WHERE w.method=$1 AND w.recipient_hex=p.current_eth_recipient)
    ORDER BY p.id LIMIT 256 ON CONFLICT DO NOTHING`, method, heads.Finalized.Height, heads.Finalized.Hash)
				if e != nil {
					return false, e
				}
			}
		}
	}
	// On a lagging replica, only an existing watch below the pin can make
	// progress. commitRange captures the empty epochs (no new issuance).
	var c ethCohort
	e = rt.db.QueryRowContext(ctx, `SELECT cursor_height,cursor_hash FROM huetix_m0.eth_scan_watch WHERE method=ANY($1) AND NOT held
 AND (NOT $3::boolean OR cursor_height<$2)
 ORDER BY attempted_at NULLS FIRST,method,recipient_hex LIMIT 1`, allowed, heads.Finalized.Height, regressed).Scan(&c.height, &c.hash)
	if errors.Is(e, sql.ErrNoRows) {
		if regressed {
			return false, ethsource.ErrUnavailable
		}
		return false, lastError
	}
	if e != nil {
		return false, e
	}
	rows, e := rt.db.QueryContext(ctx, `SELECT method,recipient_hex FROM (SELECT method,recipient_hex FROM huetix_m0.eth_scan_watch WHERE method=ANY($1) AND NOT held AND (cursor_height,cursor_hash)=($2,$3) ORDER BY attempted_at NULLS FIRST,method,recipient_hex LIMIT 256)x ORDER BY method,recipient_hex`, allowed, c.height, c.hash)
	if e != nil {
		return false, e
	}
	for rows.Next() {
		var v ethScope
		if e = rows.Scan(&v.method, &v.recipient); e != nil {
			rows.Close()
			return false, e
		}
		c.scopes = append(c.scopes, v)
	}
	e = rows.Err()
	rows.Close()
	if e != nil || len(c.scopes) == 0 {
		return false, e
	}
	m, r := c.columns()
	if _, e = rt.db.ExecContext(ctx, `UPDATE huetix_m0.eth_scan_watch w SET attempted_at=clock_timestamp()
  FROM unnest($1::text[],$2::text[]) p(method,recipient) WHERE (w.method,w.recipient_hex)=(p.method,p.recipient) AND (cursor_height,cursor_hash)=($3,$4)`, m, r, c.height, c.hash); e != nil {
		return false, e
	}
	if heads.Finalized.Height < c.height {
		rt.revokeTokenReadiness(allowed)
		return false, ethsource.ErrUnavailable
	}
	anchor := heads.Finalized
	if c.height != heads.Finalized.Height {
		anchor, e = rt.source.Header(ctx, c.height)
		if e != nil {
			rt.invalidateEvidence(allowed, e)
			return false, e
		}
	}
	if anchor.Height != c.height || anchor.Hash != c.hash {
		return false, rt.hold(ctx, c)
	}
	more, e := rt.scanRange(ctx, c, heads, anchor)
	var conflict *ethIdentityConflict
	if errors.As(e, &conflict) {
		return rt.holdIdentityConflict(ctx, conflict)
	}
	if !errors.Is(e, ethsource.ErrEvidence) {
		return more, e
	}
	// Compare only methods actually scoped to this range, not all methods
	// with some obligations. Even a singleton must lose its fresh-readiness
	// qualification immediately on malformed/contradictory provider evidence.
	byMethod := map[string][]ethScope{}
	for _, scope := range c.scopes {
		byMethod[scope.method] = append(byMethod[scope.method], scope)
	}
	if len(byMethod) < 2 {
		for method := range byMethod {
			rt.invalidateMethod(method)
		}
		return more, e
	}
	// Try the exact same range by contract to localize malformed evidence.
	// A valid contract can keep advancing without stamping the failed scope.
	var fault error
	progress, partial := false, false
	for _, method := range allowed {
		if len(byMethod[method]) == 0 {
			continue
		}
		single := ethCohort{height: c.height, hash: c.hash, scopes: byMethod[method]}
		catchup, se := rt.scanRange(ctx, single, heads, anchor)
		if errors.As(se, &conflict) {
			catchup, se = rt.holdIdentityConflict(ctx, conflict)
		}
		if errors.Is(se, ethsource.ErrRateLimit) {
			return false, se
		}
		if se != nil {
			fault = errors.Join(fault, se)
			if errors.Is(se, ethsource.ErrEvidence) {
				rt.invalidateMethod(method)
			}
		} else {
			partial = true
		}
		progress = progress || catchup
	}
	if partial {
		return progress, nil
	}
	return false, fault
}

func (rt *ethRuntime) holdIdentityConflict(ctx context.Context, c *ethIdentityConflict) (bool, error) {
	// The conflicting result was rolled back. Permanently hold only the two
	// exact durable watches named by the same immutable event identity, even
	// if the first one has advanced beyond this scan. Never change either cursor.
	_, e := rt.db.ExecContext(ctx, `UPDATE huetix_m0.eth_scan_watch SET held=true
 WHERE (method,recipient_hex) IN (($1,$2),($3,$4))`, c.observed.method, c.observed.recipient, c.persisted.method, c.persisted.recipient)
	if e != nil {
		return false, errors.Join(c, e)
	}
	slog.Warn("Ethereum finalized receipt contradiction; affected watches held")
	// The healthy watches opted in to the same cohort can retry immediately.
	return true, nil
}

func (rt *ethRuntime) scanRange(ctx context.Context, c ethCohort, heads ethsource.Heads, anchor ethsource.Header) (bool, error) {
	end := c.height
	if rt.span < 1 {
		rt.span = 128
	}
	var events []ethsource.Event
	endHeader := anchor
	if c.height < heads.Finalized.Height {
		span := min(rt.span, heads.Finalized.Height-c.height)
		scopes := make([]ethsource.Scope, 0, len(c.scopes))
		for _, v := range c.keys() {
			token, ok := ethrail.Lookup(v.method)
			if !ok {
				return false, ethsource.ErrEvidence
			}
			scopes = append(scopes, ethsource.Scope{Contract: token.Contract, Recipient: v.recipient})
		}
		var collect func([]ethsource.Scope) ([]ethsource.Event, error)
		collect = func(s []ethsource.Scope) ([]ethsource.Event, error) {
			v, e := rt.source.Scan(ctx, heads.Finalized, c.height+1, c.height+span, s)
			if !errors.Is(e, ethsource.ErrRangeLimit) || span != 1 || len(s) < 2 {
				return v, e
			}
			i := len(s) / 2
			left, e := collect(s[:i])
			if e != nil {
				return nil, e
			}
			right, e := collect(s[i:])
			if e != nil {
				return nil, e
			}
			return append(left, right...), nil
		}
		var e error
		for {
			events, e = collect(scopes)
			if !errors.Is(e, ethsource.ErrRangeLimit) || span <= 1 {
				break
			}
			span = max(1, span/2)
			rt.span = span
		}
		if e != nil {
			return false, e
		}
		end = c.height + span
		endHeader = heads.Finalized
		if end != heads.Finalized.Height {
			endHeader, e = rt.source.Header(ctx, end)
			if e != nil {
				return false, e
			}
		}
		if endHeader.Height != end || endHeader.Time < anchor.Time || endHeader.Time > heads.Finalized.Time {
			return false, ethsource.ErrEvidence
		}
	}
	e := rt.commitRange(ctx, c, heads, endHeader, events)
	return e == nil && end < heads.Finalized.Height, e
}
func (rt *ethRuntime) hold(ctx context.Context, c ethCohort) error {
	m, r := c.columns()
	_, e := rt.db.ExecContext(ctx, `UPDATE huetix_m0.eth_scan_watch w SET held=true
 FROM unnest($1::text[],$2::text[]) p(method,recipient) WHERE (w.method,w.recipient_hex)=(p.method,p.recipient) AND (cursor_height,cursor_hash)=($3,$4)`, m, r, c.height, c.hash)
	return errors.Join(errEthContradiction, e)
}
func (rt *ethRuntime) commitRange(ctx context.Context, c ethCohort, h ethsource.Heads, end ethsource.Header, ev []ethsource.Event) error {
	tx, e := rt.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	allowed := map[ethScope]bool{}
	for _, s := range c.keys() {
		var ok bool
		e = tx.QueryRowContext(ctx, `SELECT NOT held AND (cursor_height,cursor_hash)=($3,$4) FROM huetix_m0.eth_scan_watch WHERE method=$1 AND recipient_hex=$2 FOR UPDATE`, s.method, s.recipient, c.height, c.hash).Scan(&ok)
		if e != nil {
			return e
		}
		if !ok {
			return errors.New("Ethereum scope advanced, retry from persisted position")
		}
		allowed[s] = true
	}
	for _, v := range ev {
		token, ok := ethrail.Contract(v.Contract)
		if !ok || !allowed[ethScope{token.Method, v.To}] || v.Height <= c.height || v.Height > end.Height || v.Time > end.Time {
			return ethsource.ErrEvidence
		}
		args := []any{ethrail.Network, v.TxHash, "erc20_log", v.Ordinal, token.Method, v.Contract, v.From, v.To, v.Raw, v.Height, v.Time, v.BlockHash, v.TxIndex, v.LogIndex}
		n, e := tx.ExecContext(ctx, `INSERT INTO huetix_m0.eth_inbox(network,tx_id,event_kind,event_index,method,contract,sender,recipient_hex,amount_raw,block_number,block_time,block_hash,tx_index,log_index) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9::text::numeric,$10,$11,$12,$13,$14) ON CONFLICT(network,tx_id,event_kind,event_index) DO NOTHING`, args...)
		if e != nil {
			return e
		}
		inserted, e := n.RowsAffected()
		if e != nil {
			return e
		}
		if inserted == 0 {
			var same bool
			var previous ethScope
			e = tx.QueryRowContext(ctx, `SELECT method,recipient_hex,(method,contract,sender,recipient_hex,amount_raw,block_number,block_time,block_hash,tx_index,log_index)=($5,$6,$7,$8,$9::text::numeric,$10,$11,$12,$13,$14) FROM huetix_m0.eth_inbox WHERE (network,tx_id,event_kind,event_index)=($1,$2,$3,$4)`, args...).Scan(&previous.method, &previous.recipient, &same)
			if e != nil {
				return e
			}
			if !same {
				return &ethIdentityConflict{observed: ethScope{token.Method, v.To}, persisted: previous}
			}
		}
	}
	m, r := c.columns()
	stamps := make([]string, len(m))
	for i, method := range m {
		stamps[i] = rt.tokenEpoch(method)
	}
	n, e := tx.ExecContext(ctx, `UPDATE huetix_m0.eth_scan_watch w SET cursor_height=$3,cursor_hash=$4,checked_at=clock_timestamp(),checked_epoch=p.epoch,latest_height=$5,latest_time=$6,finalized_height=$7,finalized_time=$8
 FROM unnest($1::text[],$2::text[],$9::text[]) p(method,recipient,epoch) WHERE (w.method,w.recipient_hex)=(p.method,p.recipient)`, m, r, end.Height, end.Hash, h.Latest.Height, h.Latest.Time, h.Finalized.Height, h.Finalized.Time, stamps)
	if e != nil {
		return e
	}
	count, e := n.RowsAffected()
	if e != nil {
		return e
	}
	if count != int64(len(m)) {
		return fmt.Errorf("Ethereum scope cardinality changed")
	}
	return tx.Commit()
}
