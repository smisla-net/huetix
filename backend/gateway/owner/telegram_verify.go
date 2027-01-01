package owner

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"regexp"

	"github.com/gin-gonic/gin"
)

// Test preparation and confirmation are deliberately optional. Preparation
// persists exact scope and reserves an attempt while locked. Send may run
// only after that transaction commits; unknown outcome is not retry consent.
type TelegramProjectVerification struct {
	Prepare func(context.Context, *sql.Tx, string, string, TelegramTestInput) (TelegramPreparedTest, error)
	// Confirm must resolve the exact project/actor/destination/attempt inside
	// the given transaction, not search by attempt or code across routes.
	Confirm func(context.Context, *sql.Tx, string, string, TelegramConfirmInput) (TelegramProjectView, error)
}

type TelegramTestInput struct {
	ExpectedRevision *int64 `json:"expected_revision"`
	DestinationID    string `json:"destination_id"`
}
type TelegramConfirmInput struct {
	ExpectedRevision *int64 `json:"expected_revision"`
	DestinationID    string `json:"destination_id"`
	ChallengeID      string `json:"challenge_id"`
	Code             string `json:"code"`
}
type TelegramPreparedTest struct {
	ChallengeID string
	Send        func(context.Context) TelegramTestResult
}
type TelegramTestResult string

const (
	TelegramTestAccepted TelegramTestResult = "accepted"
	TelegramTestUnknown  TelegramTestResult = "unknown"
	TelegramTestRejected TelegramTestResult = "rejected"
)

var ErrTelegramTestThrottled = errors.New("telegram destination test rate limited")
var ErrTelegramTestUnverified = errors.New("telegram destination test unverified")
var telegramDestSlug = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)
var telegramChallengeID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (s *Service) telegramVerificationFailure(c *gin.Context, e error) {
	switch {
	case errors.Is(e, ErrTelegramProjectInvalid):
		invalid(c)
	case errors.Is(e, ErrTelegramProjectConflict):
		failure(c, http.StatusConflict, "telegram_revision_conflict")
	case errors.Is(e, ErrTelegramTestUnverified):
		failure(c, http.StatusConflict, "telegram_test_unverified")
	case errors.Is(e, ErrTelegramTestThrottled):
		failure(c, http.StatusTooManyRequests, "telegram_test_throttled")
	case errors.Is(e, ErrNotFound):
		missing(c)
	default:
		unavailable(c)
	}
}
func (s *Service) prepareTelegramProjectTest(c *gin.Context) {
	var u TelegramTestInput
	if !decode(c, &u) || u.ExpectedRevision == nil || *u.ExpectedRevision < 1 || !telegramDestSlug.MatchString(u.DestinationID) {
		invalid(c)
		return
	}
	tx, ok := s.beginProjectWrite(c)
	if !ok {
		return
	}
	defer tx.Rollback()
	prepared, e := s.config.Telegram.Verification.Prepare(c.Request.Context(), tx, c.Param("project_id"), s.config.Username, u)
	if e != nil {
		s.telegramVerificationFailure(c, e)
		return
	}
	if !telegramChallengeID.MatchString(prepared.ChallengeID) || prepared.Send == nil {
		unavailable(c)
		return
	}
	if !s.commitSetupWrite(c, tx) {
		return
	}
	// Send is one reserved test to the frozen destination, never a payment
	// notice or a network operation inside beginProjectWrite/commitSetupWrite.
	state := prepared.Send(c.Request.Context())
	if state != TelegramTestAccepted && state != TelegramTestRejected {
		state = TelegramTestUnknown
	}
	success(c, http.StatusOK, gin.H{"challenge_id": prepared.ChallengeID, "state": state})
}
func (s *Service) confirmTelegramProjectTest(c *gin.Context) {
	var u TelegramConfirmInput
	if !decode(c, &u) || u.ExpectedRevision == nil || *u.ExpectedRevision < 1 ||
		!telegramDestSlug.MatchString(u.DestinationID) || !telegramChallengeID.MatchString(u.ChallengeID) || !telegramChallengeID.MatchString(u.Code) {
		invalid(c)
		return
	}
	tx, ok := s.beginProjectWrite(c)
	if !ok {
		return
	}
	defer tx.Rollback()
	v, e := s.config.Telegram.Verification.Confirm(c.Request.Context(), tx, c.Param("project_id"), s.config.Username, u)
	if e != nil {
		s.telegramVerificationFailure(c, e)
		return
	}
	if s.commitSetupWrite(c, tx) {
		success(c, http.StatusOK, v)
	}
}
