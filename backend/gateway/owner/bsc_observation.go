package owner

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// BSCUSDTObservation is a read-only watcher fact, not quote or issuance.
type BSCUSDTObservation struct {
	ProjectID             string  `json:"project_id"`
	ObservedAt            *int64  `json:"observed_at"`
	Address               *string `json:"address"`
	IssuancePrerequisites *bool   `json:"issuance_prerequisites"`
	FinalizedHeight       *uint64 `json:"finalized_height"`
	MaxLagBlocks          *uint64 `json:"max_lag_blocks"`
	CursorHeight          *int64  `json:"cursor_height"`
	CursorChecked         *bool   `json:"cursor_checked"`
	SourceCooldownUntil   *int64  `json:"source_cooldown_until,omitempty"`
}

func (s *Service) bscUSDTObservation(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 900*time.Millisecond)
	defer cancel()
	project := c.Param("project_id")
	authorized := func() bool {
		switch err := s.authorizeProject(ctx, s.db, c.Request, project); {
		case err == nil:
			return true
		case errors.Is(err, ErrUnauthorized):
			failure(c, http.StatusForbidden, "auth.session_expired")
		case errors.Is(err, ErrNotFound):
			missing(c)
		default:
			unavailable(c)
		}
		return false
	}
	if !authorized() {
		return
	}
	result := s.config.BSCUSDTObservation(ctx, project)
	result.ProjectID = project
	// The database wait may outlive the session or a project transfer.
	if authorized() {
		success(c, http.StatusOK, result)
	}
}
