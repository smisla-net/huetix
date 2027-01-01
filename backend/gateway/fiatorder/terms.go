// Package fiatorder defines unmounted fixed-fiat order wire/storage values.
// It does not choose trusted sources, validate tenant grants or write invoices.
package fiatorder

import (
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
)

const (
	OriginalMoneySchemaV1 = "huetix-original-money-v1"
	FixedTermsSchemaV1    = "huetix-bsc-usdt-fixed-fiat-terms-v1"
	AmountAlgorithmV1     = "bsc-usdt-fiat-cent-half-up-v1"
)

var (
	ErrInvalidMoney    = errors.New("invalid original fiat money")
	ErrInvalidTerms    = errors.New("invalid saved fixed-fiat terms")
	ErrInvalidEvidence = errors.New("invalid fixed-fiat rate evidence")
	ErrStaleEvidence   = errors.New("fixed-fiat rate evidence is no longer valid")
	ErrLegacyCurrency  = errors.New("currency is not expressible in the legacy USD callback")
)

// OriginalMoneyV1 is the original invoice price, not an FX valuation. All
// number-like fields except Scale are strings; minor and decimal must agree.
type OriginalMoneyV1 struct {
	Schema   string              `json:"schema"`
	Currency fiatamount.Currency `json:"currency"`
	Minor    string              `json:"minor"`
	Decimal  string              `json:"decimal"`
	Scale    uint8               `json:"scale"`
}

func OriginalMoney(fiat fiatamount.Currency, decimal string) (OriginalMoneyV1, error) {
	m, err := fiatamount.ParseAmount(fiat, decimal)
	if err != nil {
		return OriginalMoneyV1{}, err
	}
	return money(m), nil
}

// ProjectLegacyUSD adds only facts actually present in a legacy USD row. It
// creates no source, manual actor, quote validity or another-fiat valuation.
func ProjectLegacyUSD(priceUSD string) (OriginalMoneyV1, error) {
	return OriginalMoney(fiatamount.USD, priceUSD)
}

func money(m fiatamount.Amount) OriginalMoneyV1 {
	return OriginalMoneyV1{Schema: OriginalMoneySchemaV1, Currency: m.Currency(), Minor: m.Minor(), Decimal: m.Decimal(), Scale: 2}
}

func parseMoney(v OriginalMoneyV1) (fiatamount.Amount, error) {
	m, err := fiatamount.ParseAmount(v.Currency, v.Decimal)
	if err != nil || v != money(m) {
		return fiatamount.Amount{}, ErrInvalidMoney
	}
	return m, nil
}

type PairV1 struct {
	Currency      fiatamount.Currency `json:"fiat"`
	Method        string              `json:"method"`
	ChainID       uint64              `json:"chain_id"`
	TokenContract string              `json:"token_contract"`
	Decimals      int                 `json:"asset_decimals"`
	Direction     string              `json:"rate_direction"`
}

func canonicalPair(fiat fiatamount.Currency) (PairV1, error) {
	p, err := fiatamount.BSCUSDTPair(fiat)
	if err != nil {
		return PairV1{}, err
	}
	return PairV1{p.Fiat, p.Method, p.ChainID, p.TokenContract, p.AssetDecimals, p.Direction}, nil
}

func (p PairV1) calcPair() fiatamount.Pair {
	return fiatamount.Pair{Fiat: p.Currency, Method: p.Method, ChainID: p.ChainID, TokenContract: p.TokenContract,
		AssetDecimals: p.Decimals, Direction: p.Direction}
}

type Mode string

const (
	Auto   Mode = "AUTO"
	Manual Mode = "MANUAL"

	// ManualSourceV1 is a reserved local policy marker, not an AUTO provider.
	ManualSourceV1 = "operator-manual"
)

// EvidenceV1 is private persistence data. The caller supplies it only
// after separate authority, provider and policy admission; buyer and
// merchant projections must not expose ManualActor or private references.
//
// AUTO maps the provider's effective and independent receive times to
// EffectiveAt and ReceivedAt (effective <= received). MANUAL maps the local
// policy's starts_at and recorded_at to those fields (recorded <= starts);
// use the reserved local marker and the manual definition revision, not a
// claimed provider. On MANUAL raw and applied must be numerically equal.
// Both timestamps must be at or before the original issue time. ValidUntil
// is the exclusive expiry of the qualified evidence or manual rule.
type EvidenceV1 struct {
	Mode            Mode      `json:"mode"`
	Pair            PairV1    `json:"qualified_pair"`
	EvidenceID      string    `json:"evidence_id"`
	Source          string    `json:"source"`
	SourceRevision  string    `json:"source_revision"`
	GlobalRevision  string    `json:"global_revision"`
	ProjectRevision string    `json:"project_revision"`
	ManualActor     string    `json:"manual_actor,omitempty"`
	RawFiatPerAsset string    `json:"raw_fiat_per_asset"`
	FiatPerAsset    string    `json:"applied_fiat_per_asset"`
	EffectiveAt     time.Time `json:"effective_at"`
	ReceivedAt      time.Time `json:"received_at"`
	ValidUntil      time.Time `json:"evidence_valid_until"`
}

type AllocationV1 struct {
	Algorithm      string `json:"algorithm"`
	PolicyRevision string `json:"policy_revision"`
	BaseAsset      string `json:"base_asset"`
	Adjustment     string `json:"adjustment_asset"`
	PayableAsset   string `json:"payable_asset"`
	PayableRaw     string `json:"payable_raw"`
	Step           uint16 `json:"adjustment_cents"`
}

type FixedTermsV1 struct {
	Schema           string          `json:"schema"`
	Original         OriginalMoneyV1 `json:"original_money"`
	Pair             PairV1          `json:"pair"`
	Evidence         EvidenceV1      `json:"quote_evidence"`
	IssuedAt         time.Time       `json:"issued_at"`
	SourceFreshUntil time.Time       `json:"source_fresh_until"`
	Allocation       AllocationV1    `json:"allocation"`
}

// FixedTerms contains value fields only. DTO returns a copy, not a mutable
// pointer or a projection that re-evaluates rates at read/settlement time.
type FixedTerms struct{ v FixedTermsV1 }

func (f FixedTerms) DTO() FixedTermsV1 { return f.v }

// IssuanceInput is scoped to the authenticated issuance transaction which
// will later check revisions and reserve the returned exact raw amount. It
// is not buyer input; this helper does not prove such authority exists.
// The storage adapter must preserve the admitted clock precision exactly, or
// normalize all timestamps to its exact precision before admission. It must
// carry a real effective policy revision, distinguishing inheritance from
// missing/unknown data; it must never invent a per-project override revision.
type IssuanceInput struct {
	Original             fiatamount.Amount
	Evidence             EvidenceV1
	AmountPolicy         fiatamount.Policy
	AmountPolicyRevision string
	MaxSourceAge         time.Duration
	SelectedStep         uint16
}

// AtIssuance validates the source's time window against the supplied
// authoritative UTC clock. The evidence expiry and deadline from effective
// time (the start time for MANUAL) are both exclusive. If admission uses only
// the manual rule's explicit expiry, pass its validity interval as MaxSourceAge
// so both cutoffs agree. This does not change the invoice's own payment expiry.
func AtIssuance(now time.Time, in IssuanceInput) (FixedTerms, error) {
	var zero FixedTerms
	if in.MaxSourceAge <= 0 || !validTime(now.UTC()) || !safeRef.MatchString(in.AmountPolicyRevision) {
		return zero, ErrInvalidTerms
	}
	e := normalizedEvidence(in.Evidence)
	p, err := canonicalPair(in.Original.Currency())
	if err != nil || p != e.Pair || !e.valid() {
		return zero, ErrInvalidEvidence
	}
	issued := now.UTC()
	sourceFreshUntil := e.EffectiveAt.Add(in.MaxSourceAge)
	if err := admitTime(e, issued, sourceFreshUntil); err != nil {
		return zero, err
	}
	q, err := fiatamount.Calculate(in.Original, fiatamount.RateInput{Pair: e.Pair.calcPair(), FiatPerAsset: e.FiatPerAsset}, in.AmountPolicy)
	if err != nil {
		return zero, err
	}
	c, err := q.Candidate(in.SelectedStep)
	if err != nil {
		return zero, err
	}
	return FixedTerms{FixedTermsV1{Schema: FixedTermsSchemaV1, Original: money(in.Original), Pair: p,
		Evidence: e, IssuedAt: issued, SourceFreshUntil: sourceFreshUntil, Allocation: allocate(c, in.AmountPolicyRevision, in.SelectedStep)}}, nil
}

// ReadSavedV1 checks the recorded domains, immutable arithmetic and validity at
// the original issue time only. It never obtains or re-authorizes a live rate.
// The actual DB owner must establish provenance and preserve saved bytes on
// replay; a freely constructed DTO is not proof of ownership or FX authority.
func ReadSavedV1(v FixedTermsV1) (FixedTerms, error) {
	var zero FixedTerms
	if v.Schema != FixedTermsSchemaV1 || v.Allocation.Algorithm != AmountAlgorithmV1 ||
		!safeRef.MatchString(v.Allocation.PolicyRevision) {
		return zero, ErrInvalidTerms
	}
	m, err := parseMoney(v.Original)
	if err != nil {
		return zero, err
	}
	p, err := canonicalPair(m.Currency())
	if err != nil || v.Pair != p || v.Evidence.Pair != p {
		return zero, ErrInvalidTerms
	}
	v.Evidence = normalizedEvidence(v.Evidence)
	v.IssuedAt, v.SourceFreshUntil = v.IssuedAt.UTC(), v.SourceFreshUntil.UTC()
	if !v.Evidence.valid() || admitTime(v.Evidence, v.IssuedAt, v.SourceFreshUntil) != nil {
		return zero, ErrInvalidTerms
	}

	// Single-value bounds below are a mathematical reconstruction only.
	// The original amount policy and fresh authority were checked at issuance.
	rate := v.Evidence.FiatPerAsset
	q, err := fiatamount.Calculate(m, fiatamount.RateInput{Pair: p.calcPair(), FiatPerAsset: rate},
		fiatamount.Policy{MinFiatMinor: m.Minor(), MaxFiatMinor: m.Minor(),
			MinFiatPerAsset: rate, MaxFiatPerAsset: rate, MaxAdjustmentCents: v.Allocation.Step})
	if err != nil {
		return zero, ErrInvalidTerms
	}
	c, err := q.Candidate(v.Allocation.Step)
	if err != nil || v.Allocation != allocate(c, v.Allocation.PolicyRevision, v.Allocation.Step) {
		return zero, ErrInvalidTerms
	}
	return FixedTerms{v}, nil
}

func allocate(c fiatamount.Candidate, revision string, step uint16) AllocationV1 {
	return AllocationV1{AmountAlgorithmV1, revision, c.BaseAsset, c.AdjustmentAsset, c.PayableAsset, c.PayableRaw, step}
}

var safeRef = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.:-]{0,95}$")
var exactRate = regexp.MustCompile("^(0|[1-9][0-9]*)([.][0-9]+)?$")

func validRate(s string) bool {
	return len(s) <= 65 && len(strings.ReplaceAll(s, ".", "")) <= 64 && exactRate.MatchString(s) &&
		strings.ContainsAny(s, "123456789")
}

func normalizedEvidence(e EvidenceV1) EvidenceV1 {
	e.EffectiveAt, e.ReceivedAt, e.ValidUntil = e.EffectiveAt.UTC(), e.ReceivedAt.UTC(), e.ValidUntil.UTC()
	return e
}

// decimalValueKey is exact on the positive decimal grammar checked above:
// only trailing fractional zeroes can differ for two equal values. This
// comparison does not rewrite the stored source/applied decimal strings.
func decimalValueKey(s string) string {
	if strings.Contains(s, ".") {
		return strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
	}
	return s
}

func (e EvidenceV1) valid() bool {
	if !safeRef.MatchString(e.EvidenceID) || !safeRef.MatchString(e.Source) || !safeRef.MatchString(e.SourceRevision) ||
		!safeRef.MatchString(e.GlobalRevision) || !safeRef.MatchString(e.ProjectRevision) ||
		!validRate(e.RawFiatPerAsset) || !validRate(e.FiatPerAsset) ||
		!validTime(e.EffectiveAt) || !validTime(e.ReceivedAt) || !validTime(e.ValidUntil) ||
		!e.EffectiveAt.Before(e.ValidUntil) || !e.ReceivedAt.Before(e.ValidUntil) {
		return false
	}
	switch e.Mode {
	case Auto:
		return e.Source != ManualSourceV1 && e.ManualActor == "" && !e.EffectiveAt.After(e.ReceivedAt)
	case Manual:
		return e.Source == ManualSourceV1 && safeRef.MatchString(e.ManualActor) && !e.ReceivedAt.After(e.EffectiveAt) &&
			decimalValueKey(e.RawFiatPerAsset) == decimalValueKey(e.FiatPerAsset)
	default:
		return false
	}
}

func validTime(t time.Time) bool {
	return !t.IsZero() && t.Year() >= 1 && t.Year() <= 9999
}

func admitTime(e EvidenceV1, issued, sourceFreshUntil time.Time) error {
	if !validTime(issued) || !validTime(sourceFreshUntil) || e.EffectiveAt.After(issued) ||
		e.ReceivedAt.After(issued) || !e.EffectiveAt.Before(sourceFreshUntil) {
		return ErrInvalidEvidence
	}
	if !issued.Before(e.ValidUntil) || !issued.Before(sourceFreshUntil) {
		return ErrStaleEvidence
	}
	return nil
}
