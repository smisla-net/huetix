package owner

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/linkv2"
)

const linkQuoteLifetime = 5 * time.Minute
const linkQuoteTicketLimit = 2048

type linkQuoteTicket struct {
	Quote   linkv2.Quote `json:"quote"`
	Expires int64        `json:"expires"`
}

func (s *Service) linkQuoteMAC(project string, claims []byte) []byte {
	mac := hmac.New(sha256.New, s.csrfKey[:])
	for _, field := range []string{"huetix/coss/payment-link-quote/v2", s.config.Origin, s.config.Username, project} {
		mac.Write([]byte(field))
		mac.Write([]byte{0})
	}
	mac.Write(claims)
	return mac.Sum(nil)
}

func (s *Service) signLinkQuote(project string, quote linkv2.Quote, now, expires time.Time) (string, error) {
	if quote.Validate() != nil || expires.Unix() <= now.Unix() || expires.After(now.Add(linkQuoteLifetime)) {
		return "", linkv2.ErrQuote
	}
	claims, err := json.Marshal(linkQuoteTicket{Quote: quote, Expires: expires.Unix()})
	if err != nil {
		return "", linkv2.ErrQuote
	}
	encoding := base64.RawURLEncoding
	return encoding.EncodeToString(claims) + "." + encoding.EncodeToString(s.linkQuoteMAC(project, claims)), nil
}

// VerifyLinkQuote authenticates a previously reviewed quote for an authorized
// link creation. Project is empty for a standalone link. Saved offers retain
// their verified quote after the short-lived ticket expires.
func (s *Service) VerifyLinkQuote(project, ticket string) (linkv2.Quote, error) {
	return s.verifyLinkQuoteAt(project, ticket, time.Now().UTC())
}

func (s *Service) verifyLinkQuoteAt(project, ticket string, now time.Time) (linkv2.Quote, error) {
	if len(ticket) > linkQuoteTicketLimit {
		return linkv2.Quote{}, linkv2.ErrQuote
	}
	raw, signature, ok := strings.Cut(ticket, ".")
	if !ok {
		return linkv2.Quote{}, linkv2.ErrQuote
	}
	encoding := base64.RawURLEncoding.Strict()
	claims, claimsErr := encoding.DecodeString(raw)
	digest, signatureErr := encoding.DecodeString(signature)
	if claimsErr != nil || signatureErr != nil || len(digest) != sha256.Size || encoding.EncodeToString(claims) != raw || encoding.EncodeToString(digest) != signature || !hmac.Equal(digest, s.linkQuoteMAC(project, claims)) {
		return linkv2.Quote{}, linkv2.ErrQuote
	}
	var signed linkQuoteTicket
	if json.Unmarshal(claims, &signed) != nil || signed.Expires <= now.Unix() || signed.Expires > now.Add(linkQuoteLifetime).Unix() || signed.Quote.Validate() != nil {
		return linkv2.Quote{}, linkv2.ErrQuote
	}
	return signed.Quote, nil
}
