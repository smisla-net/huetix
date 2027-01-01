package fiatorder

import (
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
)

const (
	ManualOriginalMoneySchemaV2 = "huetix-manual-original-money-v2"
	ManualTermsSchemaV2         = "huetix-bsc-usdt-manual-fiat-terms-v2"
	ManualAmountAlgorithmV2     = "bsc-usdt-manual-fiat-cent-half-up-v2"
	ManualTermsV2MaxBytes       = 8192
)

var manualTermsProjectV2 = regexp.MustCompile(`^prj_[a-f0-9]{32}$`)

// ManualOriginalMoneyV2 is original buyer intent, never a USD estimate.
// (currency, scale, minor) is the canonical money identity for idempotency.
// Decimal is a checked exact presentation of that same quantity.
type ManualOriginalMoneyV2 struct {
	Schema   string              `json:"schema"`
	Currency fiatamount.Currency `json:"currency"`
	Minor    string              `json:"minor"`
	Decimal  string              `json:"decimal"`
	Scale    uint8               `json:"scale"`
}

func manualOriginalV2(m fiatamount.ManualAmountV2) ManualOriginalMoneyV2 {
	return ManualOriginalMoneyV2{
		Schema: ManualOriginalMoneySchemaV2, Currency: m.Currency(), Minor: m.Minor(),
		Decimal: m.Decimal(), Scale: m.Scale(),
	}
}

func ManualPairV2(fiat fiatamount.Currency) (PairV1, error) {
	p, err := fiatamount.ManualBSCUSDTPairV2(fiat)
	if err != nil {
		return PairV1{}, err
	}
	return PairV1{p.Fiat, p.Method, p.ChainID, p.TokenContract, p.AssetDecimals, p.Direction}, nil
}

// ManualBoundsV2 is the protected amount policy snapshot. No bounds may be
// inferred or replaced while decoding a saved order.
type ManualBoundsV2 struct {
	MinFiatMinor       string `json:"min_fiat_minor"`
	MaxFiatMinor       string `json:"max_fiat_minor"`
	MinFiatPerAsset    string `json:"min_fiat_per_asset"`
	MaxFiatPerAsset    string `json:"max_fiat_per_asset"`
	MaxAdjustmentCents uint16 `json:"max_adjustment_cents"`
}

func (b ManualBoundsV2) Policy() fiatamount.Policy {
	return fiatamount.Policy{
		MinFiatMinor: b.MinFiatMinor, MaxFiatMinor: b.MaxFiatMinor,
		MinFiatPerAsset: b.MinFiatPerAsset, MaxFiatPerAsset: b.MaxFiatPerAsset,
		MaxAdjustmentCents: b.MaxAdjustmentCents,
	}
}

// ManualRuleV2 is private authoritatively captured data for one explicit
// project and pair. It is not supplied by the buyer or signed merchant
// request. GlobalRevision pins the applicable installation settings; it
// does not permit fallback to a global rate, another project, or AUTO.
type ManualRuleV2 struct {
	Pair            PairV1         `json:"pair"`
	ProjectID       string         `json:"project_id"`
	GlobalRevision  string         `json:"global_revision"`
	ProjectRevision string         `json:"project_revision"`
	ActorID         string         `json:"actor_id"`
	PolicyRevision  string         `json:"policy_revision"`
	FiatPerAsset    string         `json:"fiat_per_asset"`
	RecordedAt      time.Time      `json:"recorded_at"`
	StartsAt        time.Time      `json:"starts_at"`
	ExpiresAt       time.Time      `json:"expires_at"`
	Bounds          ManualBoundsV2 `json:"bounds"`
}

// ManualTermsV2 is a separate persisted contract, not V1 reinterpreted.
// After SQL admission, lock and reservation, save these facts together with
// the invoice/callback identity. Never put Rule (actor, bounds or revisions)
// into a buyer response or change the older typed RUB/legacy USD payloads.
type ManualTermsV2 struct {
	Schema     string                `json:"schema"`
	Original   ManualOriginalMoneyV2 `json:"original_money"`
	Pair       PairV1                `json:"pair"`
	Rule       ManualRuleV2          `json:"manual_rule"`
	IssuedAt   time.Time             `json:"issued_at"`
	Allocation AllocationV1          `json:"allocation"`
}

func manualTimeV2(t time.Time) bool {
	return validTime(t) && t.Nanosecond()%1000 == 0 // exact PostgreSQL timestamptz precision
}

func normalizeManualRuleV2(r ManualRuleV2) ManualRuleV2 {
	r.RecordedAt, r.StartsAt, r.ExpiresAt = r.RecordedAt.UTC(), r.StartsAt.UTC(), r.ExpiresAt.UTC()
	return r
}

// ManualRuleValuesV2 is the numeric and time portion of a manual rule. It
// carries no project authority, revision, recipient or callback binding.
type ManualRuleValuesV2 struct {
	Currency     fiatamount.Currency
	FiatPerAsset string
	RecordedAt   time.Time
	StartsAt     time.Time
	ExpiresAt    time.Time
	Bounds       ManualBoundsV2
}

// ValidateManualRuleValuesV2 checks that both endpoints in the protected amount
// domain use the same exact arithmetic as the ordinary Installed issuer. It has no
// effective-time or freshness decision: a valid rule may be scheduled or
// expired. A caller must still obtain real authority, current revision and
// bindings separately. It does not quote, reserve, issue or write anything.
func ValidateManualRuleValuesV2(v ManualRuleValuesV2) error {
	pair, err := ManualPairV2(v.Currency)
	if err != nil {
		return ErrInvalidEvidence
	}
	return validateManualRuleValuesV2(v, pair)
}

func validateManualRuleValuesV2(v ManualRuleValuesV2, pair PairV1) error {
	if !manualTimeV2(v.RecordedAt) || !manualTimeV2(v.StartsAt) || !manualTimeV2(v.ExpiresAt) ||
		v.RecordedAt.After(v.StartsAt) || !v.StartsAt.Before(v.ExpiresAt) {
		return ErrInvalidEvidence
	}
	for _, minor := range [...]string{v.Bounds.MinFiatMinor, v.Bounds.MaxFiatMinor} {
		m, err := fiatamount.ParseManualMinorV2(v.Currency, minor)
		if err != nil {
			return ErrInvalidEvidence
		}
		if _, err := fiatamount.CalculateManualV2(m, fiatamount.RateInput{
			Pair: pair.calcPair(), FiatPerAsset: v.FiatPerAsset,
		}, v.Bounds.Policy()); err != nil {
			return ErrInvalidEvidence
		}
	}
	return nil
}

func validateManualRuleV2(r ManualRuleV2) error {
	expected, err := ManualPairV2(r.Pair.Currency)
	if err != nil || r.Pair != expected || !manualTermsProjectV2.MatchString(r.ProjectID) ||
		!safeRef.MatchString(r.GlobalRevision) || !safeRef.MatchString(r.ProjectRevision) ||
		!safeRef.MatchString(r.PolicyRevision) || !safeRef.MatchString(r.ActorID) {
		return ErrInvalidEvidence
	}
	return validateManualRuleValuesV2(ManualRuleValuesV2{
		Currency: r.Pair.Currency, FiatPerAsset: r.FiatPerAsset, Bounds: r.Bounds,
		RecordedAt: r.RecordedAt, StartsAt: r.StartsAt, ExpiresAt: r.ExpiresAt,
	}, expected)
}

// NewManualTermsV2 constructs immutable money/quote/allocation facts at the
// issuer's trusted database time. This is not authorization, a reservation,
// or permission to expose a route. The caller must verify the exact project's
// selected revision and callback binding in the same allocation transaction.
func NewManualTermsV2(issuedAt time.Time, amount fiatamount.ManualAmountV2, rule ManualRuleV2, step uint16) (ManualTermsV2, error) {
	issuedAt, rule = issuedAt.UTC(), normalizeManualRuleV2(rule)
	if !manualTimeV2(issuedAt) {
		return ManualTermsV2{}, ErrInvalidTerms
	}
	if err := validateManualRuleV2(rule); err != nil {
		return ManualTermsV2{}, err
	}
	if issuedAt.Before(rule.StartsAt) || !issuedAt.Before(rule.ExpiresAt) {
		return ManualTermsV2{}, ErrStaleEvidence
	}
	pair, err := ManualPairV2(amount.Currency())
	if err != nil || pair != rule.Pair {
		return ManualTermsV2{}, ErrInvalidTerms
	}
	q, err := fiatamount.CalculateManualV2(amount, fiatamount.RateInput{Pair: pair.calcPair(), FiatPerAsset: rule.FiatPerAsset}, rule.Bounds.Policy())
	if err != nil {
		return ManualTermsV2{}, err
	}
	c, err := q.Candidate(step)
	if err != nil {
		return ManualTermsV2{}, err
	}
	allocation := allocate(c, rule.PolicyRevision, step)
	allocation.Algorithm = ManualAmountAlgorithmV2
	return ManualTermsV2{
		Schema: ManualTermsSchemaV2, Original: manualOriginalV2(amount), Pair: pair, Rule: rule,
		IssuedAt: issuedAt, Allocation: allocation,
	}, nil
}

// ReadManualTermsV2 checks every immutable recorded fact at original issue
// time. Current rule availability/expiry and provider state are irrelevant
// to read/replay/settlement of that existing invoice.
func ReadManualTermsV2(v ManualTermsV2) (ManualTermsV2, error) {
	if v.Schema != ManualTermsSchemaV2 {
		return ManualTermsV2{}, ErrInvalidTerms
	}
	m, err := fiatamount.ParseManualAmountV2(v.Original.Currency, v.Original.Decimal)
	if err != nil || v.Original != manualOriginalV2(m) {
		return ManualTermsV2{}, ErrInvalidMoney
	}
	v.IssuedAt, v.Rule = v.IssuedAt.UTC(), normalizeManualRuleV2(v.Rule)
	expected, err := NewManualTermsV2(v.IssuedAt, m, v.Rule, v.Allocation.Step)
	if err != nil || expected != v {
		return ManualTermsV2{}, ErrInvalidTerms
	}
	return expected, nil
}

// Reuse the exact decoded-key JSON walker used for V1 without changing any
// V1 fields. JSONB can reorder keys/whitespace; duplicate aliases, unknown
// keys, missing fields, null, non-integer scales and additional roots fail.
var manualRuleJSONV2 = fixedFiatJSONObject{
	"pair":             {object: fixedFiatPairJSONV1},
	"project_id":       {},
	"global_revision":  {},
	"project_revision": {},
	"actor_id":         {},
	"policy_revision":  {},
	"fiat_per_asset":   {},
	"recorded_at":      {},
	"starts_at":        {},
	"expires_at":       {},
	"bounds": {object: fixedFiatJSONObject{
		"min_fiat_minor": {}, "max_fiat_minor": {}, "min_fiat_per_asset": {}, "max_fiat_per_asset": {},
		"max_adjustment_cents": {kind: fixedFiatJSONInteger},
	}},
}

var manualTermsJSONV2 = fixedFiatJSONObject{
	"schema":         {},
	"original_money": {object: fixedFiatTermsJSONV1["original_money"].object},
	"pair":           {object: fixedFiatPairJSONV1},
	"manual_rule":    {object: manualRuleJSONV2},
	"issued_at":      {},
	"allocation":     {object: fixedFiatTermsJSONV1["allocation"].object},
}

func decodeManualShapeV2(raw string, shape fixedFiatJSONObject, dst any) bool {
	if len(raw) == 0 || len(raw) > ManualTermsV2MaxBytes || !utf8.ValidString(raw) {
		return false
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	if !readFixedFiatJSONObject(dec, shape) {
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		return false
	}
	dec = json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(dst) == nil
}

// DecodeManualRuleV2 verifies private saved rule shape and bounded arithmetic.
// It does not treat a scheduled/expired rule as active; only the issuer's
// subsequent NewManualTermsV2 under the scoped transaction can use the time.
func DecodeManualRuleV2(raw string) (ManualRuleV2, error) {
	var r ManualRuleV2
	if !decodeManualShapeV2(raw, manualRuleJSONV2, &r) {
		return ManualRuleV2{}, ErrInvalidEvidence
	}
	r = normalizeManualRuleV2(r)
	if err := validateManualRuleV2(r); err != nil {
		return ManualRuleV2{}, err
	}
	return r, nil
}

func DecodeManualTermsV2(raw string) (ManualTermsV2, error) {
	var v ManualTermsV2
	if !decodeManualShapeV2(raw, manualTermsJSONV2, &v) {
		return ManualTermsV2{}, ErrInvalidTerms
	}
	return ReadManualTermsV2(v)
}
