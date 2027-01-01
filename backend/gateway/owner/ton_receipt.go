package owner

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"
)

// TONReceiptReadSource injects one trusted, explicitly armed owner project.
// No request may choose the protected query's scope.
type TONReceiptReadSource interface {
	TONAddressCloseBinding
	LookupTONReceipt(context.Context, [32]byte) (time.Time, string, bool, error)
}
type tonReceiptRead struct {
	project string
	lookup  func(context.Context, [32]byte) (time.Time, string, bool, error)
}

var tonReceiptHash = regexp.MustCompile(`^[0-9a-f]{64}$`)
var tonReceiptAmount = regexp.MustCompile(`^[1-9][0-9]{0,36}$`)

func (s *Service) readTONReceiptByHash(c *gin.Context) {
	missing := func() { failure(c, http.StatusNotFound, "ton_receipt_not_verified") }
	b := s.tonReceiptRead
	project, hash := c.Param("project_id"), c.Param("tx_hash")
	if b == nil || project != b.project || !tonReceiptHash.MatchString(hash) {
		missing()
		return
	}
	var key [32]byte
	if _, err := hex.Decode(key[:], []byte(hash)); err != nil {
		missing()
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 1500*time.Millisecond)
	defer cancel()
	session, live := s.session(c.Request, true)
	if !live {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	authorize := func() bool {
		switch err := s.authorizeProject(ctx, s.db, c.Request, project); {
		case err == nil:
			if current, valid := s.session(c.Request, true); !valid || current != session {
				failure(c, http.StatusForbidden, "auth.session_expired")
				return false
			}
			return true
		case errors.Is(err, ErrUnauthorized):
			failure(c, http.StatusForbidden, "auth.session_expired")
		case errors.Is(err, ErrNotFound):
			missing()
		default:
			unavailable(c)
		}
		return false
	}
	if !authorize() {
		return
	}
	received, amount, found, err := b.lookup(ctx, key)
	if err != nil {
		unavailable(c)
		return
	}
	if !found {
		missing()
		return
	}
	// A slow read may outlive a stock session or project ownership change.
	if !authorize() {
		return
	}
	if received.IsZero() || !tonReceiptAmount.MatchString(amount) {
		unavailable(c)
		return
	}
	success(c, http.StatusOK, gin.H{"coverage": "known_gram_unlinked_receipt", "network": "ton-mainnet", "method": "ton.gram",
		"tx_hash": hash, "received_at": received.UTC(), "observed_raw": amount, "asset_decimals": 9, "linked_order": false})
}
