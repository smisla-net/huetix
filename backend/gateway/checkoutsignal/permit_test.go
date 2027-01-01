package checkoutsignal

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/paymentcontract"
)

const (
	testTrade        = "Ab0123456789CdEfGh"
	testOrigin       = "https://checkout.example"
	testInstallEpoch = 11
	testProjectEpoch = 23
	// Independent Python stdlib HMAC-SHA256 vector; the key is synthetic.
	testPermit       = "AgAAAABo53g8AAAAAAAAABd7JmGPjXAyVYT27VSXcIheOlanHi-ND5waS8VwluqM2A"
	testLegacyPermit = "AQAAAABo53g8thVYHHw3sE0bnpXCpdmp0RMiT_j2Ny-T7VZfTdNlN3w"
)

func fixtureClock() time.Time { return time.Unix(1760000000, 0) }

func originalInstall() CollectionPolicy {
	return CollectionPolicy{Enabled: true, Epoch: testInstallEpoch}
}

func authenticates(p *Permits, permit, tradeID string, installation CollectionPolicy, now time.Time) bool {
	_, ok := p.Authenticate(permit, tradeID, installation, now)
	return ok
}

func fixtureInvoice(now time.Time) Invoice {
	return Invoice{
		TradeID: testTrade, Method: paymentcontract.UsdtBep20, ChainID: orderstore.ChainID,
		TokenContract: orderstore.TokenContract, ExpiresAt: now.Add(10 * time.Minute),
		Status: "waiting", TermsReady: true,
		Installation: originalInstall(), Project: CollectionPolicy{Enabled: true, Epoch: testProjectEpoch},
	}
}

func fixtureKey(t *testing.T) (key [32]byte) {
	t.Helper()
	if _, err := rand.Read(key[:]); err != nil {
		t.Fatal("could not make independent test key")
	}
	return key
}

func goldenKey() (key [32]byte) {
	for i := range key {
		key[i] = byte(i + 1)
	}
	return key
}

func makePermits(t *testing.T, origin string, key [32]byte) *Permits {
	t.Helper()
	canonical, err := paymentcontract.AdmitTrustedCheckoutOrigin(origin)
	if err != nil || canonical.Base() != origin {
		t.Fatal("bad fixture origin")
	}
	permits, err := New(canonical, key)
	if err != nil || permits == nil {
		t.Fatal("could not initialize fixture permits")
	}
	return permits
}

func TestPermitGoldenAndReusable(t *testing.T) {
	now := fixtureClock()
	invoice := fixtureInvoice(now)
	p := makePermits(t, testOrigin, goldenKey())
	permit, ok := p.Issue(invoice, now)
	if !ok || permit != testPermit || len(permit) != 66 {
		t.Fatal("permit v2 bytes differ")
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(permit)
	if err != nil || len(raw) != 49 || raw[0] != 2 ||
		binary.BigEndian.Uint64(raw[1:9]) != 1760000060 || binary.BigEndian.Uint64(raw[9:17]) != testProjectEpoch {
		t.Fatal("invalid v2 format or deadline")
	}
	claims, ok := p.Authenticate(permit, invoice.TradeID, invoice.Installation, now)
	if !ok || claims.InstallationEpoch != testInstallEpoch || claims.ProjectEpoch != testProjectEpoch ||
		!claims.ExpiresAt.Equal(time.Unix(1760000060, 0)) {
		t.Fatal("authenticated server pair or deadline differs")
	}
	// No per-request/device identifier, state, or first-write claim.
	for i := 0; i < 2; i++ {
		if !authenticates(p, permit, invoice.TradeID, invoice.Installation, now) ||
			!p.MatchesEligibleInvoice(permit, invoice, now) {
			t.Fatal("authentic reusable permit not recognized")
		}
	}
	if got, ok := p.Issue(invoice, now); !ok || got != permit {
		t.Fatal("same input unexpectedly changed the permit")
	}
	reopened := makePermits(t, testOrigin, goldenKey())
	if !reopened.MatchesEligibleInvoice(permit, invoice, now) {
		t.Fatal("matching key and origin after restart failed")
	}
	formatted := fmt.Sprintf("%v %#v %+v", p, p, p)
	if strings.Contains(formatted, testOrigin) || strings.Contains(formatted, "1 2 3 4 5 6 7 8") {
		t.Fatal("formatted permits disclose configuration")
	}
}

func TestPermitRejectsOtherTradeOriginKeyAndAsset(t *testing.T) {
	now := fixtureClock()
	key := fixtureKey(t)
	p := makePermits(t, testOrigin, key)
	invoice := fixtureInvoice(now)
	permit, ok := p.Issue(invoice, now)
	if !ok {
		t.Fatal("positive permit missing")
	}
	for _, other := range []string{"ab0123456789CdEfGh", "Ab0123456789CdEfG2"} {
		if authenticates(p, permit, other, invoice.Installation, now) {
			t.Fatal("different exact trade accepted")
		}
	}
	if authenticates(makePermits(t, "https://elsewhere.example", key), permit, testTrade, invoice.Installation, now) ||
		authenticates(makePermits(t, "https://checkout.example:8443", key), permit, testTrade, invoice.Installation, now) ||
		authenticates(makePermits(t, testOrigin, fixtureKey(t)), permit, testTrade, invoice.Installation, now) {
		t.Fatal("different origin or key accepted")
	}
	for name, modify := range map[string]func(*Invoice){
		"other method":   func(i *Invoice) { i.Method = paymentcontract.TradeType("usdc.bep20") },
		"missing method": func(i *Invoice) { i.Method = "" },
		"other chain":    func(i *Invoice) { i.ChainID = 1 },
		"other token":    func(i *Invoice) { i.TokenContract = "0x0000000000000000000000000000000000000001" },
		"wrong casing":   func(i *Invoice) { i.TokenContract = strings.ToUpper(i.TokenContract) },
	} {
		t.Run(name, func(t *testing.T) {
			bad := invoice
			modify(&bad)
			if token, ok := p.Issue(bad, now); ok || token != "" || p.MatchesEligibleInvoice(permit, bad, now) {
				t.Fatal("out-of-scope asset accepted")
			}
		})
	}
}

func TestPermitOffAndCurrentPayability(t *testing.T) {
	now := fixtureClock()
	invoice := fixtureInvoice(now)
	p := makePermits(t, testOrigin, goldenKey())
	permit, ok := p.Issue(invoice, now)
	if !ok {
		t.Fatal("positive permit missing")
	}
	for name, modify := range map[string]func(*Invoice){
		"zero policy":     func(i *Invoice) { *i = Invoice{} },
		"global opt out":  func(i *Invoice) { i.Installation.Enabled = false },
		"project opt out": func(i *Invoice) { i.Project.Enabled = false },
		"terms absent":    func(i *Invoice) { i.TermsReady = false },
		"confirming":      func(i *Invoice) { i.Confirming = true },
		"cancelled":       func(i *Invoice) { i.Status = "cancelled" },
		"paid":            func(i *Invoice) { i.Status = "paid" },
		"expired status":  func(i *Invoice) { i.Status = "expired" },
		"unknown status":  func(i *Invoice) { i.Status = "" },
		"already expired": func(i *Invoice) { i.ExpiresAt = now },
	} {
		t.Run(name, func(t *testing.T) {
			changed := invoice
			modify(&changed)
			if token, ok := p.Issue(changed, now); ok || token != "" || p.MatchesEligibleInvoice(permit, changed, now) {
				t.Fatal("ineligible current invoice admitted")
			}
		})
	}
	disabled := invoice.Installation
	disabled.Enabled = false
	if authenticates(p, permit, testTrade, disabled, now) ||
		!authenticates(p, permit, testTrade, invoice.Installation, now) {
		t.Fatal("installed switch or staged validation mismatch")
	}
	// Both policy transitions happen well within TTL, using the same
	// signing key. A new verifier has no per-process policy history.
	for _, installationChange := range []bool{false, true} {
		changed := invoice
		policy := &changed.Project
		if installationChange {
			policy = &changed.Installation
		}
		policy.Enabled = false
		policy.Epoch++
		if issued, ok := p.Issue(changed, now); ok || issued != "" || p.MatchesEligibleInvoice(permit, changed, now) {
			t.Fatal("while OFF issued or accepted a permit")
		}
		policy.Enabled = true
		policy.Epoch++
		reopened := makePermits(t, testOrigin, goldenKey())
		oldClaims, oldOK := reopened.Authenticate(permit, testTrade, changed.Installation, now)
		wantPrelookup := !installationChange
		if oldOK != wantPrelookup || (oldOK && oldClaims.ProjectEpoch != invoice.Project.Epoch) ||
			reopened.MatchesEligibleInvoice(permit, changed, now) {
			t.Fatal("stale pair or pre-lookup project semantics changed after OFF -> ON")
		}
		fresh, ok := reopened.Issue(changed, now)
		claim, verified := reopened.Authenticate(fresh, testTrade, changed.Installation, now)
		if !ok || fresh == permit || !verified ||
			claim.InstallationEpoch != changed.Installation.Epoch || claim.ProjectEpoch != changed.Project.Epoch ||
			!reopened.MatchesEligibleInvoice(fresh, changed, now) || reopened.MatchesEligibleInvoice(fresh, invoice, now) {
			t.Fatal("fresh permit did not bind only to its new policy pair")
		}
	}
	// A zero/reset-to-zero, negative or terminal policy cannot issue.
	for _, epoch := range []int64{0, -1, -1 << 63, terminalEpoch} {
		inactive := CollectionPolicy{Enabled: true, Epoch: epoch}
		bad := invoice
		bad.Installation = inactive
		if got, ok := p.Issue(bad, now); ok || got != "" || authenticates(p, permit, testTrade, inactive, now) ||
			p.MatchesEligibleInvoice(permit, bad, now) {
			t.Fatal("invalid installation epoch admitted")
		}
		bad = invoice
		bad.Project = inactive
		if got, ok := p.Issue(bad, now); ok || got != "" || p.MatchesEligibleInvoice(permit, bad, now) {
			t.Fatal("invalid project epoch admitted")
		}
	}
	last := invoice
	last.Installation.Epoch, last.Project.Epoch = terminalEpoch-1, terminalEpoch-1
	if got, ok := p.Issue(last, now); !ok || !p.MatchesEligibleInvoice(got, last, now) {
		t.Fatal("last permitted epoch should not wrap or be prematurely rejected")
	}
	// Early authentication cannot know about cancellation or project opt-out
	// before lookup. It must be followed by authoritative current eligibility.
	invoice.Status = "cancelled"
	if !authenticates(p, permit, testTrade, invoice.Installation, now) || p.MatchesEligibleInvoice(permit, invoice, now) {
		t.Fatal("early authentication became permission to write")
	}
	var unconfigured Permits
	for _, off := range []*Permits{nil, &unconfigured} {
		if got, ok := off.Issue(fixtureInvoice(now), now); ok || got != "" ||
			authenticates(off, permit, testTrade, invoice.Installation, now) ||
			off.MatchesEligibleInvoice(permit, fixtureInvoice(now), now) {
			t.Fatal("unconfigured permits admitted a signal")
		}
	}
}

func TestPermitExclusiveExpiryAndInvoiceBound(t *testing.T) {
	now := fixtureClock()
	p := makePermits(t, testOrigin, fixtureKey(t))
	invoice := fixtureInvoice(now)
	permit, ok := p.Issue(invoice, now.Add(100*time.Millisecond))
	if !ok || !p.MatchesEligibleInvoice(permit, invoice, now.Add(time.Minute-time.Nanosecond)) ||
		authenticates(p, permit, testTrade, invoice.Installation, now.Add(time.Minute)) {
		t.Fatal("permit did not expire at the exclusive TTL boundary")
	}
	if authenticates(p, permit, testTrade, invoice.Installation, now.Add(-time.Second)) {
		t.Fatal("permit with more than maximum remaining lifetime accepted")
	}
	invoice.ExpiresAt = now.Add(3*time.Second + 900*time.Millisecond)
	if p.MatchesEligibleInvoice(permit, invoice, now) {
		t.Fatal("permit was allowed beyond saved invoice expiry")
	}
	permit, ok = p.Issue(invoice, now)
	if !ok || !p.MatchesEligibleInvoice(permit, invoice, now.Add(3*time.Second-time.Nanosecond)) ||
		authenticates(p, permit, testTrade, invoice.Installation, now.Add(3*time.Second)) {
		t.Fatal("invoice expiry was not rounded down to the exclusive deadline")
	}
	invoice.ExpiresAt = now.Add(900 * time.Millisecond)
	if permit, ok := p.Issue(invoice, now); ok || permit != "" {
		t.Fatal("no distinct representable second remains")
	}
	for _, wrong := range []time.Time{{}, time.Unix(-1, 0), time.Unix(maxUnixSecond+1, 0)} {
		if authenticates(p, testPermit, testTrade, invoice.Installation, wrong) {
			t.Fatal("out-of-range server clock accepted")
		}
	}
}

func TestPermitMalformedBoundedInputs(t *testing.T) {
	now := fixtureClock()
	p := makePermits(t, testOrigin, goldenKey())
	invoice := fixtureInvoice(now)
	for name, id := range map[string]string{
		"short": testTrade[:17], "long": testTrade + "0", "prefix": " " + testTrade[1:],
		"slash": "/" + testTrade[1:], "question": "?" + testTrade[1:],
		"newline": "\n" + testTrade[1:], "non-ascii": "é" + testTrade[2:],
		"whole url": testOrigin + "/pay/checkout/" + testTrade,
	} {
		t.Run(name, func(t *testing.T) {
			bad := invoice
			bad.TradeID = id
			if got, ok := p.Issue(bad, now); ok || got != "" || authenticates(p, testPermit, id, invoice.Installation, now) {
				t.Fatal("invalid trade format accepted")
			}
		})
	}
	for name, bad := range map[string]string{
		"padded": testPermit + "=", "short": testPermit[:65], "large": strings.Repeat("A", 4096),
		"newline replacing char": "\n" + testPermit[1:],
		"invalid alphabet":       "+" + testPermit[1:],
		"not canonical":          testPermit[:65] + "B", // same bytes with nonzero unused base64 bits
		"changed tag":            testPermit[:65] + "Q",
	} {
		t.Run(name, func(t *testing.T) {
			if authenticates(p, bad, testTrade, invoice.Installation, now) {
				t.Fatal("invalid permit accepted")
			}
		})
	}
	if authenticates(p, testLegacyPermit, testTrade, invoice.Installation, now) ||
		p.MatchesEligibleInvoice(testLegacyPermit, invoice, now) {
		t.Fatal("obsolete v1 permit admitted")
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(testPermit)
	if err != nil || len(raw) != wireSize {
		t.Fatal("invalid golden fixture")
	}
	binary.BigEndian.PutUint64(raw[expiryEnd:prefixSize], testProjectEpoch+1)
	if authenticates(p, base64.RawURLEncoding.EncodeToString(raw), testTrade, invoice.Installation, now) {
		t.Fatal("modified project epoch admitted under unchanged tag")
	}
	// Even a correctly tagged envelope is rejected outside the v2 bounds.
	validEnd := uint64(now.Unix() + 60)
	for _, tc := range []struct {
		version byte
		end     uint64
		project uint64
	}{
		{0, validEnd, testProjectEpoch}, {1, validEnd, testProjectEpoch}, {3, validEnd, testProjectEpoch},
		{2, uint64(now.Unix()), testProjectEpoch}, {2, uint64(now.Unix() + 61), testProjectEpoch},
		{2, ^uint64(0), testProjectEpoch},
		{2, validEnd, 0}, {2, validEnd, uint64(terminalEpoch)}, {2, validEnd, ^uint64(0)},
	} {
		var v [wireSize]byte
		v[0] = tc.version
		binary.BigEndian.PutUint64(v[1:expiryEnd], tc.end)
		binary.BigEndian.PutUint64(v[expiryEnd:prefixSize], tc.project)
		tag := p.tag(v[:prefixSize], invoice.Installation.Epoch, testTrade)
		copy(v[prefixSize:], tag[:])
		if authenticates(p, base64.RawURLEncoding.EncodeToString(v[:]), testTrade, invoice.Installation, now) {
			t.Fatal("out-of-policy version, expiry or project epoch admitted")
		}
	}
}

func TestPermitConfiguration(t *testing.T) {
	makePermits(t, "https://checkout.example:8443", fixtureKey(t))
	if p, err := New(paymentcontract.TrustedCheckoutOrigin{}, fixtureKey(t)); p != nil || err != errConfiguration {
		t.Fatal("empty origin or non-generic error")
	}
	origin, err := paymentcontract.AdmitTrustedCheckoutOrigin(testOrigin)
	if err != nil {
		t.Fatal("bad fixture origin")
	}
	if p, err := New(origin, [32]byte{}); p != nil || err != errConfiguration {
		t.Fatal("all-zero key or non-generic error")
	}
	for _, s := range []string{"https://checkout.example:443", "https://checkout.example:08443"} {
		origin, err := paymentcontract.AdmitTrustedCheckoutOrigin(s)
		if err != nil {
			t.Fatal("fixture did not reach noncanonical port check")
		}
		if p, err := New(origin, fixtureKey(t)); p != nil || err != errConfiguration {
			t.Fatal("noncanonical browser origin or non-generic error")
		}
	}
}
