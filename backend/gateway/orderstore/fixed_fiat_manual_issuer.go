package orderstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
)

// The saved order schema admits at most 0.04 USDT of
// allocation uplift for a typed RUB invoice. Legacy USD keeps its own cap.
const manualRUBStorageMaxAdjustmentCents = 4

var manualRUBProjectID = regexp.MustCompile("^prj_[a-f0-9]{32}$")

// ManualRUBIntent is the merchant's original fixed price only. It cannot
// select a quote, recipient, scope, scheme, amount uplift, or callback key.
type ManualRUBIntent struct {
	external string
	original fiatamount.Amount
}

func ParseManualRUBIntent(external, method, currency, amount string) (ManualRUBIntent, error) {
	if !validExternalID(external) || method != fiatamount.BSCUSDTMethod || currency != string(fiatamount.RUB) {
		return ManualRUBIntent{}, ErrInvalid
	}
	price, err := fiatamount.ParseAmount(fiatamount.RUB, amount)
	if err != nil {
		return ManualRUBIntent{}, ErrInvalid
	}
	return ManualRUBIntent{external: external, original: price}, nil
}

// ManualRUBPolicyConfig is a single protected operator rule, not an HTTP
// payload. A future selected issuer must corroborate it against its installed
// authority before any write. It does not confer callback or database access.
// CallbackVersion names a separate immutable, same-project V2 binding; it
// is not a request to change the project's legacy V1 pointer.
type ManualRUBPolicyConfig struct {
	ProjectID, ActorID, Revision         string
	InstallationRevision, AmountRevision string
	FiatPerUSDT                          string
	RecordedAt, StartsAt, EndsAt         time.Time
	CallbackVersion                      int64
	Amounts                              fiatamount.Policy
}

// ManualRUBPolicy is a validated immutable value for an explicitly scoped
// MANUAL RUB/USDT canary. The zero value authorizes no preparation.
type ManualRUBPolicy struct {
	project, amountRevision string
	callbackVersion         int64
	policy                  fiatamount.Policy
	evidence                fiatorder.EvidenceV1
	window                  time.Duration
}

// NewManualRUBPolicy checks the full configured amount domain at both
// endpoints. The exact rounding is monotone for this fixed rate. There are
// no defaults, market fallback, or silent reductions of configured limits.
func NewManualRUBPolicy(c ManualRUBPolicyConfig) (ManualRUBPolicy, error) {
	var zero ManualRUBPolicy
	if !manualRUBProjectID.MatchString(c.ProjectID) || c.CallbackVersion <= 0 ||
		c.Amounts.MaxAdjustmentCents > manualRUBStorageMaxAdjustmentCents {
		return zero, ErrInvalid
	}
	recorded, starts, ends := c.RecordedAt.UTC(), c.StartsAt.UTC(), c.EndsAt.UTC()
	window := ends.Sub(starts)
	if recorded.IsZero() || starts.IsZero() || ends.IsZero() ||
		!recorded.Equal(recorded.Truncate(time.Microsecond)) || !starts.Equal(starts.Truncate(time.Microsecond)) ||
		!ends.Equal(ends.Truncate(time.Microsecond)) || recorded.After(starts) ||
		window <= 0 || !starts.Add(window).Equal(ends) {
		return zero, ErrInvalid
	}
	pair, err := fiatamount.BSCUSDTPair(fiatamount.RUB)
	if err != nil {
		return zero, ErrUnavailable
	}
	p := ManualRUBPolicy{
		project: c.ProjectID, amountRevision: c.AmountRevision, callbackVersion: c.CallbackVersion,
		policy: c.Amounts, window: window,
		evidence: fiatorder.EvidenceV1{
			Mode: fiatorder.Manual, Source: fiatorder.ManualSourceV1,
			Pair: fiatorder.PairV1{Currency: pair.Fiat, Method: pair.Method, ChainID: pair.ChainID, TokenContract: pair.TokenContract,
				Decimals: pair.AssetDecimals, Direction: pair.Direction},
			EvidenceID: c.Revision, SourceRevision: c.Revision, GlobalRevision: c.InstallationRevision,
			ProjectRevision: c.Revision, ManualActor: c.ActorID, RawFiatPerAsset: c.FiatPerUSDT, FiatPerAsset: c.FiatPerUSDT,
			EffectiveAt: starts, ReceivedAt: recorded, ValidUntil: ends,
		},
	}
	for _, minor := range [...]string{c.Amounts.MinFiatMinor, c.Amounts.MaxFiatMinor} {
		price, err := manualRUBMinor(minor)
		if err != nil {
			return zero, ErrInvalid
		}
		if _, err := p.terms(starts, price, 0); err != nil {
			return zero, ErrInvalid
		}
	}
	return p, nil
}

func manualRUBMinor(minor string) (fiatamount.Amount, error) {
	// Parse via the existing exact currency kernel. Comparing the resulting
	// minor string also refuses noncanonical padding in operator input.
	if len(minor) == 0 || len(minor) > 31 {
		return fiatamount.Amount{}, ErrInvalid
	}
	digits := minor
	for len(digits) < 3 {
		digits = "0" + digits
	}
	price, err := fiatamount.ParseAmount(fiatamount.RUB, digits[:len(digits)-2]+"."+digits[len(digits)-2:])
	if err != nil || price.Minor() != minor {
		return fiatamount.Amount{}, ErrInvalid
	}
	return price, nil
}

func (p ManualRUBPolicy) terms(now time.Time, price fiatamount.Amount, step uint16) (fiatorder.FixedTerms, error) {
	return fiatorder.AtIssuance(now, fiatorder.IssuanceInput{
		Original: price, Evidence: p.evidence, AmountPolicy: p.policy, AmountPolicyRevision: p.amountRevision,
		MaxSourceAge: p.window, SelectedStep: step,
	})
}

// manualRUBAllocation has only planned terms. It is not an invoice or a
// response: only a confirmed commit (or authorized saved replay) may return
// the buyer projection. The eventual writer must check final readiness,
// installed policy/V2 binding and the database clock again at INSERT.
type manualRUBAllocation struct {
	originalID       string
	callbackVersion  int64
	created, expires time.Time
	terms            fiatorder.FixedTerms
	savedJSON        string
}

// prepareManualRUBAllocation is the pre-insert portion of the ordinary stock
// transaction. Caller must already hold, in order, project, authorization,
// external identity and recipient, and must roll back on any subsequent
// failure. selectBSCAllocationStep is unchanged and checks legacy USD and
// typed RUB against the same reservations and immutable order windows.
func prepareManualRUBAllocation(ctx context.Context, tx *sql.Tx, p ManualRUBPolicy, project, recipient string, in ManualRUBIntent) (manualRUBAllocation, error) {
	if tx == nil {
		return manualRUBAllocation{}, ErrUnavailable
	}
	var issued time.Time
	if err := tx.QueryRowContext(ctx, `SELECT pg_catalog.clock_timestamp()`).Scan(&issued); err != nil {
		return manualRUBAllocation{}, ErrUnavailable
	}
	return planManualRUBAllocation(p, project, in, issued.UTC(), func(created time.Time, base string) (int64, error) {
		return selectBSCAllocationStep(ctx, tx, recipient, created, base)
	})
}

func planManualRUBAllocation(p ManualRUBPolicy, project string, in ManualRUBIntent, now time.Time,
	chooseStep func(time.Time, string) (int64, error)) (manualRUBAllocation, error) {
	var zero manualRUBAllocation
	if p.project == "" || p.project != project || p.callbackVersion <= 0 {
		return zero, ErrPaymentNotReady
	}
	if in.original.Currency() != fiatamount.RUB || !validExternalID(in.external) {
		return zero, ErrInvalid
	}
	now = now.UTC()
	if chooseStep == nil || !now.Equal(now.Truncate(time.Microsecond)) {
		return zero, ErrUnavailable
	}
	t, err := p.terms(now, in.original, 0)
	if errors.Is(err, fiatamount.ErrAmountBounds) || errors.Is(err, fiatamount.ErrBelowQuantum) {
		return zero, ErrInvalid
	}
	if err != nil {
		return zero, ErrPaymentNotReady
	}
	created := now.Truncate(time.Second)
	step, err := chooseStep(created, t.DTO().Allocation.BaseAsset)
	if err != nil {
		return zero, err
	}
	if step < 0 {
		return zero, ErrUnavailable
	}
	if step > int64(p.policy.MaxAdjustmentCents) {
		return zero, ErrAmountCapacity
	}
	t, err = p.terms(now, in.original, uint16(step))
	if err != nil {
		return zero, ErrUnavailable
	}
	raw, err := json.Marshal(t.DTO())
	if err != nil {
		return zero, ErrUnavailable
	}
	reopened, err := fiatorder.ReadSavedJSONV1(string(raw))
	if err != nil || reopened.DTO() != t.DTO() {
		return zero, ErrUnavailable
	}
	return manualRUBAllocation{
		originalID: in.external, callbackVersion: p.callbackVersion, created: created,
		expires: created.Add(invoiceTTL), terms: t, savedJSON: string(raw),
	}, nil
}

// ManualRUBIssuer is explicitly selected only after the normal startup owner
// has verified the paired read/drain and narrow issuer schema, typed buyer
// reads, normal workers/delivery, and the operator's immutable policy source.
// No default constructor, environment or HTTP routing selects it.
type ManualRUBIssuer struct {
	store  *Store
	db     *sql.DB
	ready  func(context.Context, string) (bool, error)
	origin string
	policy ManualRUBPolicy
}

const manualRUBIssueSQL = `SELECT huetix_m0.issue_manual_rub_v1($1::text,$2::text,$3::text,$4::text,$5::bigint,$6::bigint,$7::jsonb)`

const manualRUBIssueAdmission = `SELECT EXISTS (
 SELECT FROM pg_catalog.pg_proc proc
 WHERE current_user=session_user
 AND proc.oid=pg_catalog.to_regprocedure('huetix_m0.issue_manual_rub_v1(text,text,text,text,bigint,bigint,jsonb)')
 AND proc.prorettype='pg_catalog.bool'::pg_catalog.regtype AND proc.prokind='f'
 AND NOT proc.proretset AND proc.provolatile='v' AND proc.prosecdef AND proc.provariadic=0
 AND pg_catalog.has_function_privilege(proc.oid,'EXECUTE')
 AND NOT pg_catalog.has_function_privilege(proc.oid,'EXECUTE WITH GRANT OPTION')
 AND NOT pg_catalog.has_column_privilege('huetix_m0.orders','fixed_fiat_terms_v1','INSERT,UPDATE,REFERENCES')
 AND NOT pg_catalog.has_column_privilege('huetix_m0.orders','fixed_fiat_callback_version','INSERT,UPDATE,REFERENCES')
 AND NOT pg_catalog.has_table_privilege('huetix_m0.fixed_fiat_callback_versions',
   'INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN,SELECT WITH GRANT OPTION')
 AND NOT pg_catalog.has_any_column_privilege('huetix_m0.fixed_fiat_callback_versions','INSERT,UPDATE,REFERENCES')
)`

// NewManualRUBIssuer verifies the necessary isolated write capability exists;
// it never grants, repairs or calls it. Complete schema/capability identity,
// protected rule provenance and compatible read/drain must already have
// been checked together by selected startup. An expired operator rule does
// not erase existing saved terms or prevent the authorized replay path.
func NewManualRUBIssuer(parent context.Context, s *Store, p ManualRUBPolicy) (*ManualRUBIssuer, error) {
	if parent == nil || s == nil || s.DB == nil || s.Ready == nil || !manualRUBProjectID.MatchString(p.project) ||
		p.callbackVersion <= 0 || p.window <= 0 {
		return nil, ErrUnavailable
	}
	origin, err := checkoutOrigin(s.CheckoutOrigin)
	if err != nil || !manualRUBCheckoutOriginFits(origin) {
		return nil, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	var admitted bool
	if err := s.DB.QueryRowContext(ctx, manualRUBIssueAdmission).Scan(&admitted); err != nil || !admitted {
		return nil, ErrUnavailable
	}
	return &ManualRUBIssuer{store: s, db: s.DB, ready: s.Ready, origin: origin, policy: p}, nil
}

func manualRUBCheckoutOriginFits(origin string) bool {
	// The portable typed reader has a 512-byte persisted URL bound.
	return len(origin)+len("/pay/checkout/")+18 <= 512
}

func (i *ManualRUBIssuer) ForStore(s *Store) bool {
	if i == nil || s == nil || i.store != s || i.db == nil || s.DB != i.db {
		return false
	}
	origin, err := checkoutOrigin(s.CheckoutOrigin)
	return err == nil && origin == i.origin
}

var manualRUBRecipient = regexp.MustCompile("^0x[a-f0-9]{40}$")

func usableManualRUBRecipient(address sql.NullString) bool {
	return address.Valid && manualRUBRecipient.MatchString(address.String) && address.String != TokenContract &&
		address.String != "0x0000000000000000000000000000000000000000"
}

const manualRUBReplayIdentity = `SELECT trade_id,method,
  (fixed_fiat_terms_v1 IS NOT NULL OR fixed_fiat_callback_version IS NOT NULL OR amount_policy='` + fixedFiatBSCOrderPolicy + `')
 FROM huetix_m0.orders WHERE project_id=$1 AND external_order_id=$2`

// One missing-row observation admits further work, not every other decoder
// error. Once found, held/corrupt typed rows and cross-method/legacy refs
// can never become a fresh allocation. The locked replay ignores live quote,
// current address, current V1 callback pointer, and Ready; expiry is returned
// only as the usual saved-order state, not an issuance precondition.
func manualRUBReplayLocked(ctx context.Context, tx *sql.Tx, origin, project string, in ManualRUBIntent) (FixedFiatSavedRead, bool, error) {
	var zero FixedFiatSavedRead
	var trade, method string
	var typed bool
	err := tx.QueryRowContext(ctx, manualRUBReplayIdentity, project, in.external).Scan(&trade, &method, &typed)
	if errors.Is(err, sql.ErrNoRows) {
		return zero, false, nil
	}
	if err != nil || trade == "" || method == "" {
		return zero, false, ErrUnavailable
	}
	if method != fiatamount.BSCUSDTMethod || !typed {
		return zero, false, ErrIntentConflict
	}
	saved, err := readFixedFiatSavedFrom(ctx, tx, origin, project, in.external, false)
	if err != nil || saved.Checkout.TradeID != trade || saved.ProjectID != project || saved.ExternalOrderID != in.external {
		return zero, false, ErrUnavailable
	}
	if saved.Checkout.Fiat != in.original.Currency() || saved.Checkout.Minor != in.original.Minor() {
		return zero, false, ErrIntentConflict
	}
	return saved, true, nil
}

func lockManualRUBReplay(ctx context.Context, tx *sql.Tx, origin, project string, in ManualRUBIntent,
	authorize func(context.Context, *sql.Tx, string) error) (FixedFiatSavedRead, bool, sql.NullString, error) {
	address, _, lockErr := lockBSCAllocationProject(ctx, tx, project)
	if lockErr != nil && !errors.Is(lockErr, ErrPaymentNotReady) {
		return FixedFiatSavedRead{}, false, sql.NullString{}, lockErr
	}
	// Same as ordinary USD: never disclose prior identity without checking
	// the actual grant, even if a previously authorized project vanished.
	if err := authorize(ctx, tx, project); err != nil {
		return FixedFiatSavedRead{}, false, sql.NullString{}, err
	}
	if lockErr != nil {
		return FixedFiatSavedRead{}, false, sql.NullString{}, ErrMissing
	}
	prior, found, err := manualRUBReplayLocked(ctx, tx, origin, project, in)
	return prior, found, address, err
}

func (i *ManualRUBIssuer) probe(ctx context.Context, project string, in ManualRUBIntent,
	authorize func(context.Context, *sql.Tx, string) error) (FixedFiatSavedRead, bool, sql.NullString, error) {
	tx, err := i.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return FixedFiatSavedRead{}, false, sql.NullString{}, ErrUnavailable
	}
	defer tx.Rollback()
	return lockManualRUBReplay(ctx, tx, i.origin, project, in, authorize)
}

// Issue reuses the stock project and recipient locks, idempotency namespace,
// health and bounded exact amount search. Its sealed SQL capability owns the
// final installed-policy/clock/V2/cursor checks and atomically inserts the
// waiting row and its usual amount_reservations row. No typed INSERT privilege
// belongs to this runtime role. A confirmed commit is the sole fresh-response path.
func (i *ManualRUBIssuer) Issue(ctx context.Context, project string, in ManualRUBIntent,
	authorize func(context.Context, *sql.Tx, string) error) (FixedFiatSavedRead, bool, error) {
	var zero FixedFiatSavedRead
	if ctx == nil || i == nil || i.db == nil || i.ready == nil || authorize == nil {
		return zero, false, ErrUnavailable
	}
	if !manualRUBProjectID.MatchString(project) || !validExternalID(in.external) || in.original.Currency() != fiatamount.RUB {
		return zero, false, ErrInvalid
	}
	if project != i.policy.project {
		return zero, false, ErrPaymentNotReady
	}

	prior, found, expected, err := i.probe(ctx, project, in, authorize)
	if err != nil || found {
		return prior, false, err
	}
	if !usableManualRUBRecipient(expected) {
		return zero, false, ErrPaymentNotReady
	}
	// No upstream call holds project/merchant/recipient locks.
	if ready, err := i.ready(ctx, expected.String); err != nil || !ready {
		return zero, false, ErrPaymentNotReady
	}
	tx, err := i.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return zero, false, ErrUnavailable
	}
	defer tx.Rollback()
	prior, found, actual, err := lockManualRUBReplay(ctx, tx, i.origin, project, in, authorize)
	if err != nil || found {
		return prior, false, err
	}
	if actual != expected {
		return zero, false, ErrPaymentNotReady
	}
	height, err := lockBSCAllocationRecipient(ctx, tx, project, actual.String)
	if err != nil {
		return zero, false, err
	}
	if height <= 0 {
		return zero, false, ErrPaymentNotReady
	}
	m, err := prepareManualRUBAllocation(ctx, tx, i.policy, project, actual.String, in)
	if err != nil {
		return zero, false, err
	}
	trade := randomTradeID()
	var inserted sql.NullBool
	if err := tx.QueryRowContext(ctx, manualRUBIssueSQL, project, m.originalID, trade, actual.String, height, m.callbackVersion, m.savedJSON).Scan(&inserted); err != nil || !inserted.Valid {
		return zero, false, ErrUnavailable
	}
	if !inserted.Bool {
		return zero, false, ErrPaymentNotReady
	}
	// A true witness does not replace exact readback. Refuse to commit if
	// installed writer emitted anything other than the ordinary saved view.
	saved, matched, err := manualRUBReplayLocked(ctx, tx, i.origin, project, in)
	if err != nil || !matched || saved.Checkout.TradeID != trade ||
		saved.Checkout.Recipient != actual.String || !saved.Checkout.CreatedAt.Equal(m.created) ||
		!saved.Checkout.ExpiresAt.Equal(m.expires) || saved.Checkout.Status != "waiting" {
		return zero, false, ErrUnavailable
	}
	expectedView, err := fiatorder.ProjectCheckoutV2(fiatorder.CheckoutRowV2{
		TradeID: trade, Method: fiatamount.BSCUSDTMethod, Recipient: actual.String,
		PayableRaw: m.terms.DTO().Allocation.PayableRaw, Status: "waiting", CreatedAt: m.created, ExpiresAt: m.expires,
	}, m.terms)
	if err != nil || saved.Checkout != expectedView {
		return zero, false, ErrUnavailable
	}
	// Reopen the exact immutable terms, locked scan boundary and shared slot before Commit.
	// The function did not get a callback secret or a caller-supplied URL.
	var persisted string
	var version int64
	var persistedHeight sql.NullInt64
	var reserved bool
	const exact = `SELECT o.fixed_fiat_terms_v1::text,o.fixed_fiat_callback_version,o.start_height,
	 EXISTS (SELECT FROM huetix_m0.amount_reservations r WHERE
	   (r.chain_id,r.token_contract,r.recipient,r.payable_raw,r.trade_id,r.expires_at)=
	   (o.chain_id,o.token_contract,o.recipient,o.payable_raw,o.trade_id,o.expires_at))
	FROM huetix_m0.orders o WHERE o.project_id=$1 AND o.external_order_id=$2 AND o.trade_id=$3
	 AND pg_catalog.octet_length(o.fixed_fiat_terms_v1::text)<=8192`
	if err := tx.QueryRowContext(ctx, exact, project, in.external, trade).Scan(&persisted, &version, &persistedHeight, &reserved); err != nil ||
		!persistedHeight.Valid || persistedHeight.Int64 != height || !reserved || version != m.callbackVersion {
		return zero, false, ErrUnavailable
	}
	reopened, err := fiatorder.ReadSavedJSONV1(persisted)
	if err != nil || reopened.DTO() != m.terms.DTO() {
		return zero, false, ErrUnavailable
	}
	if err := tx.Commit(); err != nil {
		// Never blindly issue again. Same-project same-intent replay resolves a
		// successfully committed outcome even with readiness/quote now OFF.
		return zero, false, ErrCommitUnknown
	}
	return saved, true, nil
}
