package bnbstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"errors"
	"math"
	"math/big"
	"net/url"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

const nativeInvoiceLifetime = 20 * time.Minute

type Invoice struct {
	TradeID, ProjectID, ExternalOrderID, Method, Recipient, Status, PaymentURL, CallbackProfile string
	ChainID, CallbackVersion, StartHeight                                                       int64
	CreatedAt, ExpiresAt                                                                        time.Time
	Terms                                                                                       NativeTerms
	Amount                                                                                      NativeAmount
}

type Issuer struct {
	CheckIssue     orderstore.IssueCheck
	DB             *sql.DB
	Quote          func(context.Context) (NativeQuote, error)
	CheckoutOrigin string
	Pilot          *GrossPilot
	// AcquireProof is a trusted local worker lease, never merchant input.
	// Release cannot depend on the database; the issuer may hold SQL locks.
	AcquireProof func(GrossIssueKey) (valid func() bool, release func())
	// CaptureProofRefresh observes a local normal probe around one create
	// attempt. Its waiter may only be used after that transaction has ended.
	CaptureProofRefresh func(project string) func(context.Context) bool
	// TrackIssue is a scheduling hint for the workspace observer. It holds
	// no lease and never substitutes for the proof checks in allocate.
	TrackIssue func(GrossIssueKey) func()
}

type authorizeNative func(context.Context, *sql.Tx, string) error

type nativeOrderGate struct {
	watch           Watch
	height          int64
	callbackVersion int64
	now             time.Time
	proof           GrossIssueKey
}

// CreateAuthorized is the trusted service seam, not an HTTP route. The
// callback must resolve and lock a project-scoped owner/merchant grant inside
// the supplied transaction, without network I/O. Every attempt, including
// replay and ambiguous-COMMIT readback, rechecks the grant.
func (s Issuer) CreateAuthorized(ctx context.Context, project string, in orderstore.Intent,
	authorize func(context.Context, *sql.Tx, string) error) (Invoice, bool, error) {
	amount, ok := positiveNativeDecimal(in.PriceUSD, 32, 2)
	if !ok || amount.Cmp(big.NewRat(1, 100)) < 0 || !validProject(project) || !callbackIdentifier(in.ExternalOrderID) || authorize == nil {
		return Invoice{}, false, orderstore.ErrInvalid
	}
	w, f, _ := strings.Cut(in.PriceUSD, ".")
	usd := w + "." + f + strings.Repeat("0", 2-len(f))
	if len(usd) > 32 {
		return Invoice{}, false, orderstore.ErrInvalid
	}
	if s.DB == nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	origin := nativeCheckoutOrigin(s.CheckoutOrigin)
	capture := s.CaptureProofRefresh
	budget := newNativeProofBudget(s.Pilot != nil && s.Pilot.WorkspaceGeneration > 0)
	if origin == "" || s.Quote == nil {
		capture = nil
	}
	var refresh func(context.Context) bool
	if capture != nil {
		refresh = capture(project)
	}
	pre, gate, err := s.preflight(ctx, project, in.ExternalOrderID, usd, authorize)
	if retry, done := budget.retry(ctx, refresh, err); retry != nil {
		pre, gate, err = s.preflight(retry, project, in.ExternalOrderID, usd, authorize)
		done()
	}
	if err == nil {
		return pre, false, nil
	}
	if !errors.Is(err, orderstore.ErrMissing) {
		return Invoice{}, false, err
	}
	if origin == "" || s.Quote == nil {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	if s.TrackIssue != nil {
		if finish := s.TrackIssue(gate.proof); finish != nil {
			defer finish()
		}
	}
	quote, err := s.Quote(ctx) // no SQL transaction is held over provider work
	if err != nil {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	budget.quoteReceived()
	refresh = nil
	if capture != nil && budget.remaining() > 0 {
		refresh = capture(project)
	}
	out, created, err := s.allocate(ctx, project, in.ExternalOrderID, usd, origin, gate, quote, authorize)
	if retry, done := budget.retry(ctx, refresh, err); retry != nil {
		defer done()
		return s.allocate(retry, project, in.ExternalOrderID, usd, origin, gate, quote, authorize)
	}
	return out, created, err
}

func nativeCheckoutOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" ||
		u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return ""
	}
	return "https://" + u.Host
}

func (s Issuer) preflight(ctx context.Context, project, external, usd string, authorize authorizeNative) (Invoice, nativeOrderGate, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Invoice{}, nativeOrderGate{}, orderstore.ErrUnavailable
	}
	defer tx.Rollback()
	// Inspect the immutable intent only after acquiring the same scoped
	// project lock used by the final native issuer and the other rails.
	var locked string
	err = tx.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 FOR UPDATE`, project).Scan(&locked)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Invoice{}, nativeOrderGate{}, orderstore.ErrUnavailable
	}
	if err = authorize(ctx, tx, project); err != nil {
		return Invoice{}, nativeOrderGate{}, err
	}
	prior, err := readNativeInvoice(ctx, tx, project, external, usd)
	if !errors.Is(err, orderstore.ErrMissing) {
		return prior, nativeOrderGate{}, err
	}
	// Cheap scope/readiness precheck avoids even a quote when BNB is held.
	// It is not a grant of readiness; the committing transaction rechecks.
	g, err := s.lockNativeGate(ctx, tx, project)
	if err != nil {
		return Invoice{}, nativeOrderGate{}, classifyNativeProofError(err)
	}
	live, release := s.AcquireProof(g.proof)
	if live == nil || release == nil {
		return Invoice{}, nativeOrderGate{}, errNativeProofRefresh
	}
	defer release()
	if !live() {
		return Invoice{}, nativeOrderGate{}, errNativeProofRefresh
	}
	return Invoice{}, g, orderstore.ErrMissing
}

func (s Issuer) allocate(ctx context.Context, project, external, usd, origin string, pre nativeOrderGate, quote NativeQuote,
	authorize authorizeNative) (Invoice, bool, error) {
	conn, err := s.DB.Conn(ctx)
	if err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	defer tx.Rollback()
	// Same lock order as existing issuer/settlement: project → its scoped
	// credential → receiving proof → orders/reservations.
	var locked string
	err = tx.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 FOR UPDATE`, project).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	if err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	if err = authorize(ctx, tx, project); err != nil {
		return Invoice{}, false, err
	}
	prior, err := readNativeInvoice(ctx, tx, project, external, usd)
	if !errors.Is(err, orderstore.ErrMissing) {
		return prior, false, err
	}
	g, err := s.lockNativeGate(ctx, tx, project)
	if err != nil {
		return Invoice{}, false, classifyNativeProofError(err)
	}
	if g.watch != pre.watch || g.callbackVersion != pre.callbackVersion {
		// Don't silently replace the paying address or key chosen under a
		// different scoped configuration with a new set during provider work.
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	live, release := s.AcquireProof(g.proof)
	if live == nil || release == nil {
		return Invoice{}, false, errNativeProofRefresh
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	if !live() {
		return Invoice{}, false, errNativeProofRefresh
	}
	plan, err := PlanBNBAmounts(usd, quote, g.now)
	if errors.Is(err, ErrNativeCapacity) {
		return Invoice{}, false, orderstore.ErrAmountCapacity
	}
	if err != nil {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	created := g.now.Truncate(time.Second)
	expires := created.Add(nativeInvoiceLifetime)
	occupied, err := nativeOccupied(ctx, tx, g.watch, created, plan)
	if err != nil {
		return Invoice{}, false, err
	}
	proposal, err := plan.FirstAvailable(g.watch, occupied)
	if errors.Is(err, ErrNativeCapacity) {
		return Invoice{}, false, orderstore.ErrAmountCapacity
	}
	if err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	// Match the existing checkout route's fixed 18-character trade ID.
	trade := rand.Text()[:18]
	a, t := proposal.Amount, proposal.Terms
	if !live() {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	n, err := tx.ExecContext(ctx, `INSERT INTO huetix_m0.orders
	  (trade_id,project_id,external_order_id,method,chain_id,recipient,payable_raw,price_usd,
	   amount_policy,quote_source_version,quote_observed_at,payment_url,start_height,callback_version,created_at,expires_at,status,
	   bnb_callback_profile,bnb_rate_usd_per_asset,bnb_base_amount,bnb_adjustment_amount,bnb_payable_amount)
	  SELECT $1,$2,$3,'bsc.bnb',56,$4,$5::numeric,$6::numeric,$7,$8,$9,$10,$11,$12,$13,$14,'waiting',
	   $15,$16::numeric,$17::numeric,$18::numeric,$19::numeric
	  WHERE extract(epoch FROM clock_timestamp()) BETWEEN $20::bigint AND $20::bigint+$21::bigint`,
		trade, project, external, g.watch.Recipient, a.PayableWei, t.PriceUSD, t.AmountPolicy, t.QuoteSourceVersion,
		t.QuoteObservedAt, origin+"/pay/checkout/"+trade, g.height+1, g.callbackVersion, created, expires,
		NativeCallbackProfile, t.RateUSDPerBNB, a.BaseBNB, a.AdjustmentBNB, a.PayableBNB, g.proof.BlockTime, int64(GrossProofLifetime/time.Second))
	if err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	if rows, err := n.RowsAffected(); err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	} else if rows != 1 {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.bnb_amount_reservations
	  (chain_id,method,project_id,recipient,payable_wei,trade_id,expires_at)
	  VALUES(56,'bsc.bnb',$1,$2,$3::numeric,$4,$5)`, project, g.watch.Recipient, a.PayableWei, trade, expires)
	if err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	o, err := readNativeInvoice(ctx, tx, project, external, usd)
	if err != nil || o.TradeID != trade {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	var finish time.Time
	if err = tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&finish); err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	if !live() || !grossFreshAt(g.proof.BlockTime, finish) {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	err = tx.Commit()
	// The proof authorizes the old transaction only. Unknown-COMMIT
	// readback may need a different pooled connection and no live proof.
	release()
	release = nil
	if err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
		fresh, fail := s.DB.BeginTx(ctx, nil)
		if fail == nil {
			defer fresh.Rollback()
			if authErr := authorize(ctx, fresh, project); authErr == nil {
				if saved, readErr := readNativeInvoice(ctx, fresh, project, external, usd); readErr == nil && saved.TradeID == trade {
					return saved, false, nil
				}
			} else {
				return Invoice{}, false, authErr
			}
		}
		return Invoice{}, false, orderstore.ErrCommitUnknown
	}
	return o, true, nil
}

func grossFreshAt(block int64, now time.Time) bool {
	age := now.Sub(time.Unix(block, 0))
	return block > 0 && age >= 0 && age <= GrossProofLifetime
}

func (s Issuer) lockNativeGate(ctx context.Context, tx *sql.Tx, project string) (nativeOrderGate, error) {
	if s.CheckIssue != nil {
		if err := s.CheckIssue(ctx, tx, project); err != nil {
			return nativeOrderGate{}, err
		}
	}
	if s.Pilot == nil || s.AcquireProof == nil || !s.Pilot.Validate() || s.Pilot.Project != project {
		return nativeOrderGate{}, orderstore.ErrPaymentNotReady
	}
	p := *s.Pilot
	var g nativeOrderGate
	g.watch.ProjectID = project
	var destination, key string
	var checked time.Time
	var blockTime int64
	// The native hold uses this same fence before touching readiness.
	// Take the lock before the shared frontier/certificate locks.
	var fenceAt sql.NullTime
	var fencedRecipient string
	err := tx.QueryRowContext(ctx, `SELECT f.recipient,f.held_at
	  FROM huetix_m0.bnb_settlement_fences f JOIN huetix_m0.projects p
	  ON (f.project_id,f.recipient)=(p.id,p.current_address)
	  WHERE p.id=$1 FOR SHARE OF f`, project).Scan(&fencedRecipient, &fenceAt)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && fenceAt.Valid) {
		return nativeOrderGate{}, orderstore.ErrPaymentNotReady
	}
	if err != nil {
		return nativeOrderGate{}, orderstore.ErrUnavailable
	}
	err = tx.QueryRowContext(ctx, `SELECT w.recipient,w.start_height,w.start_parent_hash,s.height,g.callback_version,
	  frozen_cb.destination,frozen_cb.signing_key,r.checked_at,s.block_time,s.block_hash,s.probe_ticket,s.watch_generation
	  FROM huetix_m0.projects p
	  JOIN huetix_m0.bnb_watch w ON (w.project_id,w.recipient)=(p.id,p.current_address)
	  JOIN huetix_m0.bnb_issuance_readiness r USING(project_id,recipient)
	  JOIN huetix_m0.bnb_scan_state s ON s.singleton
	  `+grossCallbackJoins+` WHERE `+grossCallbackPredicate+`
	  AND r.state='ready' AND s.held_hash IS NULL AND NOT s.probe_checking
	  AND r.probe_ticket=s.probe_ticket
	  AND (s.accepted_height,s.accepted_hash,s.accepted_time)=(s.height,s.block_hash,s.block_time)
	  AND (r.height,r.block_hash,r.block_time,r.watch_generation)=(s.height,s.block_hash,s.block_time,s.watch_generation)
	  AND s.last_generation=s.watch_generation AND s.height>=w.start_height
	  AND r.checked_at BETWEEN clock_timestamp()-($10::bigint*interval '1 second') AND clock_timestamp()
	  AND s.block_time BETWEEN extract(epoch FROM clock_timestamp())-$10::bigint AND extract(epoch FROM clock_timestamp())
	  FOR SHARE OF r,s`, append(grossCallbackArgs(p), int64(GrossProofLifetime/time.Second))...).
		Scan(&g.watch.Recipient, &g.watch.StartHeight, &g.watch.StartParentHash, &g.height,
			&g.callbackVersion, &destination, &key, &checked, &blockTime, &g.proof.Hash, &g.proof.Ticket, &g.proof.Generation)
	if errors.Is(err, sql.ErrNoRows) {
		return nativeOrderGate{}, orderstore.ErrPaymentNotReady
	}
	if err != nil {
		return nativeOrderGate{}, orderstore.ErrUnavailable
	}
	if fencedRecipient != p.Recipient || !validWatch(g.watch, bnbsource.Anchor{Height: uint64(g.height)}) || g.height >= math.MaxInt64 ||
		g.callbackVersion < 1 || !qualifiedNativeCallback(destination, key) {
		return nativeOrderGate{}, orderstore.ErrPaymentNotReady
	}
	// A statement can wait for a readiness or coverage lock. Check wall time
	// again now that both scoped rows are locked rather than issuing under
	// the timestamp from before the wait.
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&g.now); err != nil {
		return nativeOrderGate{}, orderstore.ErrUnavailable
	}
	g.now = g.now.UTC()
	g.proof.Project, g.proof.Recipient, g.proof.Height, g.proof.BlockTime = project, g.watch.Recipient, g.height, blockTime
	if checked.After(g.now) || g.now.Sub(checked) > GrossProofLifetime || !grossFreshAt(blockTime, g.now) {
		return nativeOrderGate{}, orderstore.ErrPaymentNotReady
	}
	return g, nil
}

func nativeOccupied(ctx context.Context, tx *sql.Tx, w Watch, now time.Time, p NativeAmountPlan) (map[NativeReservationKey]struct{}, error) {
	// Never free early Paid/Cancelled slots. Retained order rows provide an
	// extra conservative fence if an active reservation is missing.
	if _, err := tx.ExecContext(ctx, `DELETE FROM huetix_m0.bnb_amount_reservations
	  WHERE (chain_id,method,project_id,recipient)=(56,'bsc.bnb',$1,$2) AND expires_at<=$3`,
		w.ProjectID, w.Recipient, now); err != nil {
		return nil, orderstore.ErrUnavailable
	}
	candidates := p.Candidates()
	if len(candidates) == 0 {
		return nil, orderstore.ErrAmountCapacity
	}
	rows, err := tx.QueryContext(ctx, `SELECT trunc(payable_wei)::text FROM huetix_m0.bnb_amount_reservations
	  WHERE (chain_id,method,project_id,recipient)=(56,'bsc.bnb',$1,$2) AND expires_at>$3
	  AND payable_wei BETWEEN $4::numeric AND $5::numeric
	  UNION SELECT trunc(payable_raw)::text FROM huetix_m0.orders
	  WHERE method='bsc.bnb' AND (project_id,bnb_recipient)=($1,$2) AND expires_at>$3
	  AND payable_raw BETWEEN $4::numeric AND $5::numeric`, w.ProjectID, w.Recipient, now,
		candidates[0].PayableWei, candidates[len(candidates)-1].PayableWei)
	if err != nil {
		return nil, orderstore.ErrUnavailable
	}
	defer rows.Close()
	o := make(map[NativeReservationKey]struct{})
	for rows.Next() {
		var raw string
		if err = rows.Scan(&raw); err != nil || !validWei(raw) {
			return nil, orderstore.ErrUnavailable
		}
		o[NativeReservationKey{ChainID: 56, Method: bnbsource.Method, Recipient: w.Recipient, PayableWei: raw}] = struct{}{}
	}
	if rows.Err() != nil {
		return nil, orderstore.ErrUnavailable
	}
	return o, nil
}

func readNativeInvoice(ctx context.Context, q nativeQueryer, project, external, usd string) (Invoice, error) {
	var trade, rail, policy string
	var same sql.NullBool
	err := q.QueryRowContext(ctx, `SELECT trade_id,method,amount_policy,price_usd=$3::numeric FROM huetix_m0.orders
	  WHERE project_id=$1 AND external_order_id=$2`, project, external, usd).Scan(&trade, &rail, &policy, &same)
	if errors.Is(err, sql.ErrNoRows) {
		return Invoice{}, orderstore.ErrMissing
	}
	if err != nil {
		return Invoice{}, orderstore.ErrUnavailable
	}
	if !same.Valid {
		if rail != "usdt.bep20" || policy != "bsc-usdt-fiat-cent-half-up-v1" || !nativeCanonicalTradeID(trade) {
			return Invoice{}, orderstore.ErrUnavailable
		}
		return Invoice{}, nativeFixedFiatPrior(ctx, q, project, external, trade)
	}
	if policy == "bsc-usdt-fiat-cent-half-up-v1" {
		return Invoice{}, orderstore.ErrUnavailable
	}
	if rail != bnbsource.Method {
		return Invoice{}, orderstore.ErrIntentConflict
	}
	if policy != NativeAmountPolicy || !nativeCanonicalTradeID(trade) {
		return Invoice{}, orderstore.ErrUnavailable
	}
	if !same.Bool {
		return Invoice{}, orderstore.ErrIntentConflict
	}
	o := Invoice{ProjectID: project, ExternalOrderID: external, Method: rail}
	err = q.QueryRowContext(ctx, `SELECT trade_id,recipient,chain_id,start_height,callback_version,payment_url,created_at,expires_at,
	  CASE WHEN status='waiting' AND expires_at<=clock_timestamp() THEN 'expired' ELSE status END,
	  price_usd::text,bnb_rate_usd_per_asset::text,quote_source_version,amount_policy,quote_observed_at,
	  trim_scale(bnb_base_amount)::text,trim_scale(bnb_adjustment_amount)::text,trim_scale(bnb_payable_amount)::text,
	  trunc(bnb_base_amount*1000000000000000000)::text,trunc(bnb_adjustment_amount*1000000000000000000)::text,
	  trunc(payable_raw)::text,bnb_callback_profile
	  FROM huetix_m0.orders WHERE project_id=$1 AND external_order_id=$2
	  AND method='bsc.bnb' AND chain_id=56 AND token_contract IS NULL AND trade_id=$3`, project, external, trade).
		Scan(&o.TradeID, &o.Recipient, &o.ChainID, &o.StartHeight, &o.CallbackVersion, &o.PaymentURL, &o.CreatedAt, &o.ExpiresAt, &o.Status,
			&o.Terms.PriceUSD, &o.Terms.RateUSDPerBNB, &o.Terms.QuoteSourceVersion, &o.Terms.AmountPolicy, &o.Terms.QuoteObservedAt,
			&o.Amount.BaseBNB, &o.Amount.AdjustmentBNB, &o.Amount.PayableBNB, &o.Amount.BaseWei, &o.Amount.AdjustmentWei, &o.Amount.PayableWei, &o.CallbackProfile)
	if err != nil || o.Terms.AmountPolicy != policy || !validRecipient(o.Recipient) || !validWei(o.Amount.PayableWei) || o.CallbackProfile != NativeCallbackProfile {
		return Invoice{}, orderstore.ErrUnavailable
	}
	o.CreatedAt, o.ExpiresAt, o.Terms.QuoteObservedAt = o.CreatedAt.UTC(), o.ExpiresAt.UTC(), o.Terms.QuoteObservedAt.UTC()
	return o, nil
}

// Inspect only bounded saved terms on the same already authorized typed
// identity. Old schemas never need the optional table or columns on the
// ordinary USD path. Neither validation nor the result is payment evidence.
func nativeFixedFiatPrior(ctx context.Context, q nativeQueryer, project, ref, trade string) error {
	row := fiatorder.CheckoutRowV2{TradeID: trade, Method: "usdt.bep20"}
	var raw sql.NullString
	err := q.QueryRowContext(ctx, `SELECT
	  CASE WHEN pg_catalog.octet_length(o.fixed_fiat_terms_v1::text)<=$5 THEN o.fixed_fiat_terms_v1::text END,
	  o.recipient,pg_catalog.trunc(o.payable_raw)::text,o.created_at,o.expires_at,o.status
	FROM huetix_m0.orders o
	WHERE (o.project_id,o.external_order_id,o.trade_id)=($1,$2,$3)
	  AND (o.method,o.chain_id,o.token_contract)=('usdt.bep20',56,$4)
	  AND o.amount_policy='bsc-usdt-fiat-cent-half-up-v1'
	  AND o.price_usd IS NULL AND o.rate_usd_per_usdt IS NULL
	  AND EXISTS(SELECT FROM huetix_m0.fixed_fiat_callback_versions v
	    WHERE (v.project_id,v.version)=(o.project_id,o.fixed_fiat_callback_version)
	      AND v.version=o.callback_version AND v.profile='huetix-paid-v2')`,
		project, ref, trade, orderstore.TokenContract, fiatorder.SavedTermsV1MaxBytes).
		Scan(&raw, &row.Recipient, &row.PayableRaw, &row.CreatedAt, &row.ExpiresAt, &row.Status)
	if err != nil || !raw.Valid {
		return orderstore.ErrUnavailable
	}
	terms, err := fiatorder.ReadSavedJSONV1(raw.String)
	if err != nil || terms.DTO().Evidence.Mode != fiatorder.Manual {
		return orderstore.ErrUnavailable
	}
	if _, err := fiatorder.ProjectCheckoutV2(row, terms); err != nil {
		return orderstore.ErrUnavailable
	}
	return orderstore.ErrIntentConflict
}

func nativeCanonicalTradeID(id string) bool {
	if len(id) != 18 {
		return false
	}
	for j := 0; j < len(id); j++ {
		c := id[j]
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
			return false
		}
	}
	return true
}
