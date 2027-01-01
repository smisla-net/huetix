// Package checkoutgeo admits optional coarse checkout geography from a
// pinned, locally controlled edge. It neither sees IP addresses nor decides
// whether an invoice was paid. Nothing here is wired to the ordinary listener.
package checkoutgeo

import (
	"context"
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"time"
)

const (
	claimDomain    = "huetix-checkout-country/v1\x00"
	claimWindow    = 30 * time.Second
	readyWindow    = 15 * time.Second
	writeBudget    = 150 * time.Millisecond
	UnknownCountry = CountryCode("unknown")
)

var (
	ErrConfiguration = errors.New("checkout geography configuration refused")
	ErrWrite         = errors.New("checkout geography write unavailable")
)

type CountryCode string

type Scope struct {
	Installation [16]byte
	ProjectID    string
	TradeID      string
}

type PolicySwitch struct {
	Enabled  bool
	Revision uint64
}

// ConsentProof is supplied by the trusted consent adapter. The same
// invoice in a different browser exchange is not the same consent.
type ConsentProof struct {
	PolicySwitch
	ExchangeBinding [32]byte
}

type Policy struct {
	Scope        Scope
	Installation PolicySwitch
	Project      PolicySwitch
	Consent      ConsentProof
}

type Revisions struct {
	Installation uint64
	Project      uint64
	Consent      uint64
}

// FirstReady must come from the one authoritative first eligible Ready
// observation in this exact admitted checkout exchange, never the request
// body or a fresh reread guessed from an order status. ExchangeBinding is
// ephemeral integrity input, not a visitor identifier or a stored field.
type FirstReady struct {
	Scope           Scope
	ExchangeBinding [32]byte
	ObservedAt      time.Time
}

// Claim has fixed wire-signing bytes, given in CHECKOUT-ANALYTICS-P1.md.
// It is supplied by the configured edge, not by a buyer or general-purpose
// forwarding header. Only a genuine signed UnknownCountry permits "unknown".
type Claim struct {
	Scope             Scope
	ExchangeBinding   [32]byte
	Country           CountryCode
	IssuedUnixSecond  uint64
	Policy            Revisions
	SourceRevision    uint64
	CatalogueRevision uint64
	Signature         [ed25519.SignatureSize]byte
}

type TrustedSource struct {
	Installation      [16]byte
	PublicKey         [ed25519.PublicKeySize]byte
	SourceRevision    uint64
	CatalogueRevision uint64
	Countries         []CountryCode
}

// Verifier is immutable and safe for concurrent calls. A nil or zero
// verifier cannot admit an observation.
type Verifier struct {
	installation      [16]byte
	publicKey         [ed25519.PublicKeySize]byte
	sourceRevision    uint64
	catalogueRevision uint64
	countries         map[CountryCode]struct{}
}

func NewVerifier(src TrustedSource) (*Verifier, error) {
	if src.Installation == [16]byte{} || src.PublicKey == [ed25519.PublicKeySize]byte{} ||
		!validRevision(src.SourceRevision) || !validRevision(src.CatalogueRevision) ||
		len(src.Countries) == 0 || len(src.Countries) > 249 {
		return nil, ErrConfiguration
	}
	countries := make(map[CountryCode]struct{}, len(src.Countries))
	for _, code := range src.Countries {
		if !lexicalCountry(code) {
			return nil, ErrConfiguration
		}
		if _, duplicate := countries[code]; duplicate {
			return nil, ErrConfiguration
		}
		countries[code] = struct{}{}
	}
	return &Verifier{
		installation: src.Installation, publicKey: src.PublicKey, sourceRevision: src.SourceRevision,
		catalogueRevision: src.CatalogueRevision, countries: countries,
	}, nil
}

type Outcome string

const (
	Off                  Outcome = "off"
	NoObservation        Outcome = "no_observation"
	RecordedKnownCountry Outcome = "recorded_known_country"
	RecordedUnknown      Outcome = "recorded_unknown"
)

// Observation is the minimal persistence projection. Unexported fields
// prevent other packages from constructing a nonzero verified observation.
// There is no address, original signature, exchange binding or visitor key.
type Observation struct {
	scope             Scope
	country           CountryCode
	observedAt        time.Time
	policy            Revisions
	sourceRevision    uint64
	catalogueRevision uint64
}

func (o Observation) Scope() Scope              { return o.scope }
func (o Observation) Country() CountryCode      { return o.country }
func (o Observation) ObservedAt() time.Time     { return o.observedAt }
func (o Observation) Policy() Revisions         { return o.policy }
func (o Observation) SourceRevision() uint64    { return o.sourceRevision }
func (o Observation) CatalogueRevision() uint64 { return o.catalogueRevision }

// FirstWriter is an isolated adapter, not a payment writer. With the
// same durable first Ready fact, it must recheck installation/project/consent
// epochs, exact invoice/scope and authoritative Ready time in the insert
// transaction. Only a committed first unique observation may be reported true;
// declined, duplicate, unknown-COMMIT and changed authority never overwrite it.
type FirstWriter func(context.Context, Observation) (bool, error)

// Record verifies the exact first Ready exchange, then hands the minimal fact
// to a bounded scoped first-writer. It never retries or returns source/store
// errors verbatim. A bare country from a request is never a default.
func (v *Verifier) Record(ctx context.Context, p Policy, ready FirstReady, claim Claim, now time.Time, write FirstWriter) (Outcome, error) {
	if !p.Installation.Enabled || !p.Project.Enabled || !p.Consent.Enabled {
		return Off, nil
	}
	if ctx.Err() != nil || write == nil || v == nil || len(v.countries) == 0 {
		return NoObservation, nil
	}
	epoch, issued, ok := v.admitClaim(p, ready.Scope, ready.ExchangeBinding, claim, now)
	if !ok || !validTime(ready.ObservedAt) || ready.ObservedAt.After(now) ||
		ready.ObservedAt.Before(issued) || ready.ObservedAt.Sub(issued) > readyWindow {
		return NoObservation, nil
	}
	ctx, cancel := context.WithTimeout(ctx, writeBudget)
	defer cancel()
	if ctx.Err() != nil {
		return NoObservation, nil
	}
	recorded, err := write(noRequestContext{ctx}, Observation{
		scope: p.Scope, country: claim.Country, observedAt: ready.ObservedAt.UTC(), policy: epoch,
		sourceRevision: v.sourceRevision, catalogueRevision: v.catalogueRevision,
	})
	if err != nil {
		return NoObservation, ErrWrite
	}
	if !recorded {
		return NoObservation, nil
	}
	if claim.Country == UnknownCountry {
		return RecordedUnknown, nil
	}
	return RecordedKnownCountry, nil
}

func (v *Verifier) admitClaim(p Policy, scope Scope, binding [32]byte, claim Claim, now time.Time) (Revisions, time.Time, bool) {
	var zero Revisions
	if v == nil || len(v.countries) == 0 || !p.Installation.Enabled || !p.Project.Enabled || !p.Consent.Enabled {
		return zero, time.Time{}, false
	}
	epoch := Revisions{p.Installation.Revision, p.Project.Revision, p.Consent.Revision}
	if !validScope(p.Scope) || p.Scope.Installation != v.installation ||
		p.Scope != scope || p.Scope != claim.Scope || binding == [32]byte{} ||
		claim.ExchangeBinding != binding || p.Consent.ExchangeBinding != binding ||
		!validRevision(epoch.Installation) || !validRevision(epoch.Project) || !validRevision(epoch.Consent) ||
		claim.Policy != epoch || claim.SourceRevision != v.sourceRevision || claim.CatalogueRevision != v.catalogueRevision ||
		!validTime(now) || claim.IssuedUnixSecond == 0 || claim.IssuedUnixSecond > uint64(now.Unix()) {
		return zero, time.Time{}, false
	}
	issued := time.Unix(int64(claim.IssuedUnixSecond), 0)
	if now.Sub(issued) > claimWindow {
		return zero, time.Time{}, false
	}
	if _, present := v.countries[claim.Country]; !present && claim.Country != UnknownCountry {
		return zero, time.Time{}, false
	}
	if !ed25519.Verify(v.publicKey[:], signingBytes(claim), claim.Signature[:]) {
		return zero, time.Time{}, false
	}
	return epoch, issued, true
}

// Analytics adapters receive cancellation/deadlines, not the request's
// middleware/context values, which may contain identifying metadata.
type noRequestContext struct{ context.Context }

func (noRequestContext) Value(any) any { return nil }

func signingBytes(claim Claim) []byte {
	b := make([]byte, 0, len(claimDomain)+16+36+18+32+2+6*8)
	b = append(b, claimDomain...)
	b = append(b, claim.Scope.Installation[:]...)
	b = append(b, claim.Scope.ProjectID...)
	b = append(b, claim.Scope.TradeID...)
	b = append(b, claim.ExchangeBinding[:]...)
	if claim.Country == UnknownCountry {
		b = append(b, 0, 0)
	} else {
		b = append(b, claim.Country...)
	}
	for _, n := range []uint64{claim.IssuedUnixSecond, claim.Policy.Installation, claim.Policy.Project, claim.Policy.Consent,
		claim.SourceRevision, claim.CatalogueRevision} {
		b = binary.BigEndian.AppendUint64(b, n)
	}
	return b
}

func lexicalCountry(code CountryCode) bool {
	return len(code) == 2 && code[0] >= 'A' && code[0] <= 'Z' && code[1] >= 'A' && code[1] <= 'Z'
}

func validRevision(revision uint64) bool { return revision > 0 && revision < 1<<63 }

func validTime(t time.Time) bool {
	return t.Year() >= 2020 && t.Year() <= 9998
}

func validScope(scope Scope) bool {
	if scope.Installation == [16]byte{} || !validProjectID(scope.ProjectID) || len(scope.TradeID) != 18 {
		return false
	}
	for _, b := range []byte(scope.TradeID) {
		if (b < '0' || b > '9') && (b < 'A' || b > 'Z') && (b < 'a' || b > 'z') {
			return false
		}
	}
	return true
}

func validProjectID(id string) bool {
	if len(id) != 36 || id[:4] != "prj_" {
		return false
	}
	for _, b := range []byte(id[4:]) {
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') {
			return false
		}
	}
	return true
}
