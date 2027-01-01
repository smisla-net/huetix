package orderstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
)

// ManualFiatIntentV2 is the original, exact fiat price requested for an
// ordinary order. Its fields cannot select a rate, rule, recipient, or callback.
type ManualFiatIntentV2 struct {
	external string
	pair     fiatamount.Pair
	original fiatamount.ManualAmountV2
}

func ParseManualFiatIntentV2(external, method, currency, amount string) (ManualFiatIntentV2, error) {
	code := fiatamount.Currency(currency)
	pair, err := fiatamount.ManualBSCUSDTPairV2(code)
	if err != nil || method != pair.Method || !validExternalID(external) {
		return ManualFiatIntentV2{}, ErrInvalid
	}
	original, err := fiatamount.ParseManualAmountV2(code, amount)
	if err != nil {
		return ManualFiatIntentV2{}, ErrInvalid
	}
	return ManualFiatIntentV2{external: external, pair: pair, original: original}, nil
}

func (in ManualFiatIntentV2) Reference() string                   { return in.external }
func (in ManualFiatIntentV2) Pair() fiatamount.Pair               { return in.pair }
func (in ManualFiatIntentV2) Original() fiatamount.ManualAmountV2 { return in.original }

func (in ManualFiatIntentV2) valid() bool {
	pair, err := fiatamount.ManualBSCUSDTPairV2(in.original.Currency())
	return err == nil && pair == in.pair && in.original.Minor() != "" && validExternalID(in.external)
}

// ManualFiatIssuerV2 serves one exact Store and the separately installed common
// MANUAL capability on BSC USDT. It does not replace legacy USD, the historical
// single-currency RUB issuer, or select any market or network provider.
type ManualFiatIssuerV2 struct {
	store  *Store
	db     *sql.DB
	ready  func(context.Context, string) (bool, error)
	origin string
}

const commonManualFiatAdmission = `SELECT current_user=session_user
	AND EXISTS (
	 SELECT FROM pg_catalog.pg_proc p
	 WHERE p.oid=pg_catalog.to_regprocedure('huetix_m0.read_manual_fiat_rule_v2(text,text,text)')
	  AND p.prorettype='pg_catalog.record'::pg_catalog.regtype AND p.proretset
	  AND p.prokind='f' AND p.provolatile='v' AND p.prosecdef AND p.provariadic=0
	  AND pg_catalog.has_function_privilege(p.oid,'EXECUTE')
	  AND NOT pg_catalog.has_function_privilege(p.oid,'EXECUTE WITH GRANT OPTION')
	  AND NOT EXISTS (
	   SELECT FROM pg_catalog.aclexplode(COALESCE(p.proacl,pg_catalog.acldefault('f',p.proowner))) a
	   WHERE a.grantee=0 AND a.privilege_type='EXECUTE')
	)
	AND EXISTS (
	 SELECT FROM pg_catalog.pg_proc p
	 WHERE p.oid=pg_catalog.to_regprocedure('huetix_m0.issue_manual_fiat_v2(text,text,text,text,bigint,bigint,jsonb)')
	  AND p.prorettype='pg_catalog.bool'::pg_catalog.regtype AND NOT p.proretset
	  AND p.prokind='f' AND p.provolatile='v' AND p.prosecdef AND p.provariadic=0
	  AND pg_catalog.has_function_privilege(p.oid,'EXECUTE')
	  AND NOT pg_catalog.has_function_privilege(p.oid,'EXECUTE WITH GRANT OPTION')
	  AND NOT EXISTS (
	   SELECT FROM pg_catalog.aclexplode(COALESCE(p.proacl,pg_catalog.acldefault('f',p.proowner))) a
	   WHERE a.grantee=0 AND a.privilege_type='EXECUTE')
	)
	AND NOT pg_catalog.has_column_privilege('huetix_m0.orders','fixed_fiat_terms_v1','INSERT,UPDATE,REFERENCES')
	AND NOT pg_catalog.has_column_privilege('huetix_m0.orders','fixed_fiat_callback_version','INSERT,UPDATE,REFERENCES')
	AND NOT pg_catalog.has_table_privilege('huetix_m0.fixed_fiat_callback_versions',
	 'INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN,SELECT WITH GRANT OPTION')
	AND NOT pg_catalog.has_any_column_privilege('huetix_m0.fixed_fiat_callback_versions','INSERT,UPDATE,REFERENCES')`

// NewManualFiatIssuerV2 checks the required narrow privileges without invoking
// either function. Selected startup must separately pin the approved installed
// profile, authority and version-compatible read/drain path; this check cannot
// install them and is not itself authority to change payment configuration.
func NewManualFiatIssuerV2(parent context.Context, s *Store) (*ManualFiatIssuerV2, error) {
	if parent == nil || s == nil || s.DB == nil || s.Ready == nil {
		return nil, ErrUnavailable
	}
	origin, err := checkoutOrigin(s.CheckoutOrigin)
	if err != nil || !manualRUBCheckoutOriginFits(origin) {
		return nil, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	var ok bool
	if err := s.DB.QueryRowContext(ctx, commonManualFiatAdmission).Scan(&ok); err != nil || !ok {
		return nil, ErrUnavailable
	}
	return &ManualFiatIssuerV2{store: s, db: s.DB, ready: s.Ready, origin: origin}, nil
}

func (i *ManualFiatIssuerV2) ForStore(s *Store) bool {
	if i == nil || s == nil || i.store != s || i.db == nil || i.db != s.DB {
		return false
	}
	origin, err := checkoutOrigin(s.CheckoutOrigin)
	return err == nil && origin == i.origin
}

// Only the existing authorized project/reference namespace is used. A
// malformed typed row, different method, or historical legacy USD row is not a
// fresh identity and cannot open another reservation.
const commonManualReplayIdentity = `SELECT trade_id,method,
	(fixed_fiat_terms_v1 IS NOT NULL OR fixed_fiat_callback_version IS NOT NULL OR amount_policy IN ('` +
	fixedFiatBSCOrderPolicy + `','` + fiatorder.ManualAmountAlgorithmV2 + `'))
 FROM huetix_m0.orders WHERE project_id=$1 AND external_order_id=$2`

func commonManualReplayLocked(ctx context.Context, tx *sql.Tx, origin, project string, in ManualFiatIntentV2) (FixedFiatSavedRead, bool, error) {
	var zero FixedFiatSavedRead
	var trade, method string
	var typed bool
	err := tx.QueryRowContext(ctx, commonManualReplayIdentity, project, in.external).Scan(&trade, &method, &typed)
	if errors.Is(err, sql.ErrNoRows) {
		return zero, false, nil
	}
	if err != nil || !fixedFiatReadTradeID.MatchString(trade) || method == "" {
		return zero, false, ErrUnavailable
	}
	if !typed || method != in.pair.Method {
		return zero, false, ErrIntentConflict
	}
	saved, err := readFixedFiatSavedFrom(ctx, tx, origin, project, in.external, false)
	if err != nil || saved.Checkout.TradeID != trade || saved.ProjectID != project || saved.ExternalOrderID != in.external {
		return zero, false, ErrUnavailable
	}
	v := saved.Checkout
	if v.Method != method || v.ChainID != in.pair.ChainID || v.TokenContract != in.pair.TokenContract ||
		v.AssetDecimals != in.pair.AssetDecimals {
		return zero, false, ErrUnavailable
	}
	if v.Fiat != in.original.Currency() || v.Minor != in.original.Minor() || v.Scale != in.original.Scale() {
		return zero, false, ErrIntentConflict
	}
	if v.Money != in.original.Decimal() {
		return zero, false, ErrUnavailable
	}
	return saved, true, nil
}

func lockCommonManualReplay(ctx context.Context, tx *sql.Tx, origin, project string, in ManualFiatIntentV2,
	authorize func(context.Context, *sql.Tx, string) error) (FixedFiatSavedRead, bool, sql.NullString, error) {
	address, _, lockErr := lockBSCAllocationProject(ctx, tx, project)
	if lockErr != nil && !errors.Is(lockErr, ErrPaymentNotReady) {
		return FixedFiatSavedRead{}, false, sql.NullString{}, lockErr
	}
	if err := authorize(ctx, tx, project); err != nil {
		return FixedFiatSavedRead{}, false, sql.NullString{}, err
	}
	if lockErr != nil {
		return FixedFiatSavedRead{}, false, sql.NullString{}, ErrMissing
	}
	prior, found, err := commonManualReplayLocked(ctx, tx, origin, project, in)
	return prior, found, address, err
}

func (i *ManualFiatIssuerV2) probe(ctx context.Context, project string, in ManualFiatIntentV2,
	authorize func(context.Context, *sql.Tx, string) error) (FixedFiatSavedRead, bool, sql.NullString, error) {
	tx, err := i.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return FixedFiatSavedRead{}, false, sql.NullString{}, ErrUnavailable
	}
	defer tx.Rollback()
	return lockCommonManualReplay(ctx, tx, i.origin, project, in, authorize)
}

const commonManualRuleSQL = `
 SELECT CASE WHEN pg_catalog.octet_length(m.rule::text)<=8192 THEN m.rule::text END,m.callback_version
 FROM huetix_m0.read_manual_fiat_rule_v2($1::text,$2::text,$3::text) m LIMIT 2`

func commonManualRuleInTx(ctx context.Context, tx *sql.Tx, project string, in ManualFiatIntentV2) (fiatorder.ManualRuleV2, int64, error) {
	var zero fiatorder.ManualRuleV2
	rows, err := tx.QueryContext(ctx, commonManualRuleSQL, project, in.pair.Method, string(in.pair.Fiat))
	if err != nil {
		return zero, 0, ErrUnavailable
	}
	defer rows.Close()
	if !rows.Next() {
		if rows.Err() != nil {
			return zero, 0, ErrUnavailable
		}
		return zero, 0, ErrPaymentNotReady
	}
	var raw sql.NullString
	var version sql.NullInt64
	if err := rows.Scan(&raw, &version); err != nil || !raw.Valid || !version.Valid || version.Int64 <= 0 ||
		rows.Next() || rows.Err() != nil {
		return zero, 0, ErrUnavailable
	}
	rule, err := fiatorder.DecodeManualRuleV2(raw.String)
	if err != nil || rule.ProjectID != project || !commonManualPairMatches(rule.Pair, in.pair) {
		return zero, 0, ErrUnavailable
	}
	return rule, version.Int64, nil
}

func commonManualPairMatches(a fiatorder.PairV1, b fiatamount.Pair) bool {
	return a.Currency == b.Fiat && a.Method == b.Method && a.ChainID == b.ChainID &&
		a.TokenContract == b.TokenContract && a.Decimals == b.AssetDecimals && a.Direction == b.Direction
}

type commonManualFiatAllocation struct {
	terms   fiatorder.ManualTermsV2
	encoded []byte
	created time.Time
}

func prepareCommonManualAllocation(ctx context.Context, tx *sql.Tx, recipient string, in ManualFiatIntentV2, rule fiatorder.ManualRuleV2) (commonManualFiatAllocation, error) {
	var issued time.Time
	if err := tx.QueryRowContext(ctx, `SELECT pg_catalog.clock_timestamp()`).Scan(&issued); err != nil {
		return commonManualFiatAllocation{}, ErrUnavailable
	}
	return planCommonManualAllocation(in, rule, issued.UTC(), func(created time.Time, base string) (int64, error) {
		return selectBSCAllocationStep(ctx, tx, recipient, created, base)
	})
}

func planCommonManualAllocation(in ManualFiatIntentV2, rule fiatorder.ManualRuleV2, now time.Time,
	chooseStep func(time.Time, string) (int64, error)) (commonManualFiatAllocation, error) {
	var zero commonManualFiatAllocation
	if !in.valid() || !commonManualPairMatches(rule.Pair, in.pair) || chooseStep == nil {
		return zero, ErrUnavailable
	}
	if now.Before(rule.StartsAt) || !now.Before(rule.ExpiresAt) {
		return zero, ErrPaymentNotReady
	}
	now = now.UTC()
	base, err := fiatorder.NewManualTermsV2(now, in.original, rule, 0)
	if errors.Is(err, fiatamount.ErrAmountBounds) || errors.Is(err, fiatamount.ErrBelowQuantum) {
		return zero, ErrInvalid
	}
	if err != nil {
		return zero, ErrUnavailable
	}
	created := now.Truncate(time.Second)
	step, err := chooseStep(created, base.Allocation.BaseAsset)
	if err != nil {
		return zero, err
	}
	if step < 0 {
		return zero, ErrUnavailable
	}
	if step > int64(rule.Bounds.MaxAdjustmentCents) {
		return zero, ErrAmountCapacity
	}
	terms, err := fiatorder.NewManualTermsV2(now, in.original, rule, uint16(step))
	if err != nil {
		return zero, ErrUnavailable
	}
	raw, err := json.Marshal(terms)
	if err != nil || len(raw) > fiatorder.ManualTermsV2MaxBytes {
		return zero, ErrUnavailable
	}
	if !sameCommonManualTerms(raw, string(raw)) {
		return zero, ErrUnavailable
	}
	return commonManualFiatAllocation{terms: terms, encoded: raw, created: created}, nil
}

func sameCommonManualTerms(expected []byte, saved string) bool {
	terms, err := fiatorder.DecodeManualTermsV2(saved)
	if err != nil {
		return false
	}
	canonical, err := json.Marshal(terms)
	return err == nil && bytes.Equal(canonical, expected)
}

const issueCommonManualFiatSQL = `SELECT huetix_m0.issue_manual_fiat_v2(
	$1::text,$2::text,$3::text,$4::text,$5::bigint,$6::bigint,$7::jsonb)`

// Issue first locks and authorizes the stock identity. Replay precedes health
// and rates. Fresh issuance checks the same recipient outside the SQL locks,
// then reacquires and authorizes that identity and reads the sole durable
// MANUAL rule. No market client is involved. The narrow function must recheck
// installed revision, DB clock, stock cursor, exact slot and callback before
// atomic insert; no direct typed write belongs to the runtime.
func (i *ManualFiatIssuerV2) Issue(ctx context.Context, project string, in ManualFiatIntentV2,
	authorize func(context.Context, *sql.Tx, string) error) (FixedFiatSavedRead, bool, error) {
	var zero FixedFiatSavedRead
	if ctx == nil || i == nil || !i.ForStore(i.store) || i.ready == nil || authorize == nil {
		return zero, false, ErrUnavailable
	}
	if !fixedFiatReadProjectID.MatchString(project) || !in.valid() {
		return zero, false, ErrInvalid
	}
	prior, found, expected, err := i.probe(ctx, project, in, authorize)
	if err != nil || found {
		return prior, false, err
	}
	if !usableManualRUBRecipient(expected) {
		return zero, false, ErrPaymentNotReady
	}
	readiness := i.ready
	var check IssueCheck
	if i.store.SelectBSC != nil {
		readiness, check = i.store.SelectBSC()
		if readiness == nil || check == nil {
			return zero, false, ErrPaymentNotReady
		}
	}
	if ready, err := readiness(ctx, expected.String); err != nil || !ready {
		return zero, false, ErrPaymentNotReady
	}
	tx, err := i.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return zero, false, ErrUnavailable
	}
	defer tx.Rollback()
	prior, found, actual, err := lockCommonManualReplay(ctx, tx, i.origin, project, in, authorize)
	if err != nil || found {
		return prior, false, err
	}
	if actual != expected {
		return zero, false, ErrPaymentNotReady
	}
	if check != nil {
		if err := check(ctx, tx, project); err != nil {
			return zero, false, err
		}
	}
	height, err := lockBSCAllocationRecipient(ctx, tx, project, actual.String)
	if err != nil {
		return zero, false, err
	}
	if height <= 0 {
		return zero, false, ErrPaymentNotReady
	}
	rule, callbackVersion, err := commonManualRuleInTx(ctx, tx, project, in)
	if err != nil {
		return zero, false, err
	}
	planned, err := prepareCommonManualAllocation(ctx, tx, actual.String, in, rule)
	if err != nil {
		return zero, false, err
	}
	trade := randomTradeID()
	var inserted sql.NullBool
	if err := tx.QueryRowContext(ctx, issueCommonManualFiatSQL, project, actual.String, trade, in.external, height,
		callbackVersion, string(planned.encoded)).Scan(&inserted); err != nil || !inserted.Valid {
		return zero, false, ErrUnavailable
	}
	if !inserted.Bool {
		return zero, false, ErrPaymentNotReady
	}
	saved, matched, err := commonManualReplayLocked(ctx, tx, i.origin, project, in)
	if err != nil || !matched || saved.CallbackProfile != FixedFiatCallbackProfileV3 {
		return zero, false, ErrUnavailable
	}
	want, err := fiatorder.ProjectManualCheckoutV3(fiatorder.CheckoutRowV2{
		TradeID: trade, Method: in.pair.Method, Recipient: actual.String,
		PayableRaw: planned.terms.Allocation.PayableRaw, Status: "waiting", CreatedAt: planned.created,
		ExpiresAt: planned.created.Add(invoiceTTL),
	}, planned.terms)
	if err != nil || saved.Checkout != want {
		return zero, false, ErrUnavailable
	}
	const exact = `SELECT o.fixed_fiat_terms_v1::text,o.fixed_fiat_callback_version,o.start_height,
	 EXISTS (SELECT FROM huetix_m0.amount_reservations r WHERE
	   (r.chain_id,r.token_contract,r.recipient,r.payable_raw,r.trade_id,r.expires_at)=
	   (o.chain_id,o.token_contract,o.recipient,o.payable_raw,o.trade_id,o.expires_at))
	 FROM huetix_m0.orders o WHERE o.project_id=$1 AND o.external_order_id=$2 AND o.trade_id=$3
	 AND pg_catalog.octet_length(o.fixed_fiat_terms_v1::text)<=8192`
	var persisted string
	var version int64
	var storedHeight sql.NullInt64
	var reserved bool
	if err := tx.QueryRowContext(ctx, exact, project, in.external, trade).Scan(&persisted, &version, &storedHeight, &reserved); err != nil ||
		!storedHeight.Valid || storedHeight.Int64 != height || !reserved || version != callbackVersion ||
		!sameCommonManualTerms(planned.encoded, persisted) {
		return zero, false, ErrUnavailable
	}
	if err := tx.Commit(); err != nil {
		return zero, false, ErrCommitUnknown
	}
	return saved, true, nil
}
