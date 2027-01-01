package owner

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
)

// The report scans historical evidence that ordinary payment operations
// do not need. Keep at most one request in this path per process, with
// no queue. This is an admission bound, not a separate PostgreSQL pool
// or a guarantee about database CPU/IO under load.
var merchantReportSlots = make(chan struct{}, 1)

const merchantReportBudget = 5 * time.Second

// The stock routes have already checked HTTPS, the in-memory owner
// session and CSRF. Call this before the first project or catalog query.
func merchantReportAdmission(c *gin.Context, next func(*gin.Context)) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), merchantReportBudget)
	defer cancel()
	if ctx.Err() != nil {
		unavailable(c)
		return
	}
	select {
	case merchantReportSlots <- struct{}{}:
		defer func() { <-merchantReportSlots }()
	default:
		// Admission does not inspect the project, so overload never
		// distinguishes a user's project from another or a missing one.
		c.Header("Retry-After", "2")
		unavailable(c)
		return
	}
	c.Request = c.Request.WithContext(ctx)
	next(c)
}
