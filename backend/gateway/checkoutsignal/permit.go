// Package checkoutsignal contains the unused first-display permit and HTTP
// prototype. It does not mount a route, collect signals, or affect orders.
package checkoutsignal

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"net/url"
	"strconv"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/paymentcontract"
)

const (
	permitVersion = 2
	permitTTL     = time.Minute
	expiryEnd     = 1 + 8         // wire version + exclusive expiry in Unix seconds
	prefixSize    = expiryEnd + 8 // authenticated project collection epoch
	wireSize      = prefixSize + sha256.Size
	encodedSize   = (wireSize*8 + 5) / 6 // unpadded base64url, always 66 bytes
	maxUnixSecond = 253402300799         // final whole second of year 9999
	terminalEpoch = int64(1<<63 - 1)     // reserved permanently disabled in the store contract
	purpose       = "huetix.simplem0.checkout-ready\x00"
)

var errConfiguration = errors.New("checkout signal permit configuration unavailable")

// CollectionPolicy is the current server-owned opt-in and durable revision of
// an installation or project. The zero value and terminal epoch are OFF.
// A snapshot loaded before a policy change is not current.
type CollectionPolicy struct {
	Enabled bool
	Epoch   int64
}

func (p CollectionPolicy) active() bool { return p.Enabled && p.Epoch > 0 && p.Epoch < terminalEpoch }

// AuthenticatedPermit contains the authenticated server deadline and the
// exact epoch pair, for the same trade ID passed to Authenticate. It is not
// authority to write; the store must recheck both current epochs, flags and
// that exact immutable invoice in the first-write transaction.
type AuthenticatedPermit struct {
	InstallationEpoch int64
	ProjectEpoch      int64
	ExpiresAt         time.Time
}

// Invoice is evidence supplied by the caller from an authoritative saved
// invoice and current server policy. Never build it from the signal body.
// Status is the saved order's current stock status; TermsReady comes from
// the stock checkout's validated coordinates. Confirming means the checkout
// would show provisional confirmation rather than ready-to-pay terms.
type Invoice struct {
	TradeID       string
	Method        paymentcontract.TradeType
	ChainID       int64
	TokenContract string
	ExpiresAt     time.Time
	Status        string

	Installation CollectionPolicy
	Project      CollectionPolicy
	TermsReady   bool
	Confirming   bool
}

// Permits is safe for concurrent use. A zero value is disabled.
// The signing closure retains configuration without storing key bytes in a
// struct field that ordinary formatting could accidentally print.
type Permits struct {
	tag            func([]byte, int64, string) [sha256.Size]byte
	ingressMatches func(host, origin string) bool
}

// New binds a dedicated, random 32-byte analytics permit key to the checkout
// origin admitted from trusted server configuration. Do not pass an origin
// made from a request header or reuse a session, callback, or merchant API key.
// Explicit default or zero-padded ports are not canonical browser origins.
func New(origin paymentcontract.TrustedCheckoutOrigin, key [32]byte) (*Permits, error) {
	base := origin.Base()
	if base == "" || len(base) > len("https://")+253+6 || key == ([32]byte{}) {
		return nil, errConfiguration
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, errConfiguration
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n == 443 || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return nil, errConfiguration
		}
	}

	// Fixed lengths keep the MAC input unambiguous. The installation epoch
	// is signed but not carried on the wire; the receiver must supply its
	// current server policy. The asset and origin are not client claims.
	asset := string(paymentcontract.UsdtBep20) + "\x00" + strconv.Itoa(orderstore.ChainID) + "\x00" + orderstore.TokenContract + "\x00"
	return &Permits{tag: func(prefix []byte, installationEpoch int64, tradeID string) [sha256.Size]byte {
		var installation [8]byte
		binary.BigEndian.PutUint64(installation[:], uint64(installationEpoch))
		mac := hmac.New(sha256.New, key[:])
		_, _ = mac.Write([]byte(purpose))
		_, _ = mac.Write(prefix)
		_, _ = mac.Write(installation[:])
		_, _ = mac.Write([]byte(tradeID))
		_, _ = mac.Write([]byte(asset))
		_, _ = mac.Write([]byte(base))
		var result [sha256.Size]byte
		copy(result[:], mac.Sum(nil))
		return result
	}, ingressMatches: func(host, origin string) bool {
		return host == u.Host && origin == base
	}}, nil
}

// Issue returns no permit if collection is off, the current project or
// invoice is ineligible, or its expiry floors to the current second or
// earlier. Both policy epochs and now come from the server. It does not
// record a display.
func (p *Permits) Issue(invoice Invoice, now time.Time) (string, bool) {
	if p == nil || p.tag == nil {
		return "", false
	}
	nowSecond, invoiceEnd, ok := eligible(invoice, now)
	if !ok {
		return "", false
	}
	end := min(invoiceEnd, nowSecond+int64(permitTTL/time.Second))
	var raw [wireSize]byte
	raw[0] = permitVersion
	binary.BigEndian.PutUint64(raw[1:expiryEnd], uint64(end))
	binary.BigEndian.PutUint64(raw[expiryEnd:prefixSize], uint64(invoice.Project.Epoch))
	tag := p.tag(raw[:prefixSize], invoice.Installation.Epoch, invoice.TradeID)
	copy(raw[prefixSize:], tag[:])
	return base64.RawURLEncoding.EncodeToString(raw[:]), true
}

// Authenticate cheaply checks format, expiry and the MAC against the
// current installation policy before invoice lookup. A checked project
// epoch is an authenticated claim, not proof it is still current. Neither
// a MAC nor a successful return proves rendering, eligibility or a write.
func (p *Permits) Authenticate(permit, tradeID string, installation CollectionPolicy, now time.Time) (AuthenticatedPermit, bool) {
	if p == nil || p.tag == nil || !installation.active() || len(permit) != encodedSize || !validTradeID(tradeID) {
		return AuthenticatedPermit{}, false
	}
	nowSecond, ok := positiveUnixSecond(now)
	if !ok {
		return AuthenticatedPermit{}, false
	}
	var raw [wireSize]byte
	n, err := base64.RawURLEncoding.Strict().Decode(raw[:], []byte(permit))
	if err != nil || n != wireSize || raw[0] != permitVersion {
		return AuthenticatedPermit{}, false
	}
	end := binary.BigEndian.Uint64(raw[1:expiryEnd])
	project := binary.BigEndian.Uint64(raw[expiryEnd:prefixSize])
	if end > maxUnixSecond || end <= uint64(nowSecond) || end-uint64(nowSecond) > uint64(permitTTL/time.Second) ||
		project == 0 || project >= uint64(terminalEpoch) {
		return AuthenticatedPermit{}, false
	}
	want := p.tag(raw[:prefixSize], installation.Epoch, tradeID)
	if !hmac.Equal(want[:], raw[prefixSize:]) {
		return AuthenticatedPermit{}, false
	}
	return AuthenticatedPermit{
		InstallationEpoch: installation.Epoch,
		ProjectEpoch:      int64(project),
		ExpiresAt:         time.Unix(int64(end), 0).UTC(),
	}, true
}

// MatchesEligibleInvoice additionally requires the current matching project
// policy and payable saved invoice. It is advisory until a future store
// checks the authenticated epoch pair and eligibility at the first write.
// Replays intentionally pass while valid; dedup is per original invoice,
// not per epoch or device.
func (p *Permits) MatchesEligibleInvoice(permit string, invoice Invoice, now time.Time) bool {
	_, end, eligibleNow := eligible(invoice, now)
	if !eligibleNow {
		return false
	}
	claims, ok := p.Authenticate(permit, invoice.TradeID, invoice.Installation, now)
	return ok && claims.ProjectEpoch == invoice.Project.Epoch && claims.ExpiresAt.Unix() <= end
}

func eligible(invoice Invoice, now time.Time) (int64, int64, bool) {
	if !invoice.Installation.active() || !invoice.Project.active() || invoice.Status != "waiting" ||
		!invoice.TermsReady || invoice.Confirming ||
		!validTradeID(invoice.TradeID) || invoice.Method != paymentcontract.UsdtBep20 ||
		invoice.ChainID != orderstore.ChainID || invoice.TokenContract != orderstore.TokenContract {
		return 0, 0, false
	}
	nowSecond, nowOK := positiveUnixSecond(now)
	end, endOK := positiveUnixSecond(invoice.ExpiresAt)
	return nowSecond, end, nowOK && endOK && end > nowSecond
}

func positiveUnixSecond(t time.Time) (int64, bool) {
	s := t.Unix()
	return s, !t.IsZero() && s > 0 && s <= maxUnixSecond
}

// Same exact 18-character ASCII contract as the stock order HTTP route;
// no trimming, folding, unescaping or interpretation as a URL is allowed.
func validTradeID(id string) bool {
	if len(id) != 18 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}
