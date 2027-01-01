package owner

import (
	"net/http"
	"net/url"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/audience"
)

// MountCheckoutAudience exposes only a read of an operator-published closed
// week. Enabling, writing or deleting counters is never an HTTP operation.
func (s *Service) MountCheckoutAudience(r *gin.Engine, dir string) {
	if dir == "" {
		return
	}
	r.GET("/api/admin/projects/:project_id/checkout-analytics/audience", noStore, s.RequireOwner, func(c *gin.Context) {
		merchantReportAdmission(c, func(c *gin.Context) {
			if !s.ownsProject(c) {
				return
			}
			q, err := url.ParseQuery(c.Request.URL.RawQuery)
			if err != nil || len(q) != 1 || len(q["week"]) != 1 {
				invalid(c)
				return
			}
			project := c.Param("project_id")
			result, err := audience.Read(dir, project, q.Get("week"), time.Now())
			if err != nil || c.Request.Context().Err() != nil {
				unavailable(c)
				return
			}
			if !s.ownsProject(c) {
				return
			}
			// The operator can turn collection off while the second project
			// lookup is in progress. Do not return the pre-change snapshot.
			current := c.Request.Context().Err() == nil && result.StillCurrent(dir, time.Now())
			if _, ok := s.session(c.Request, true); !ok {
				failure(c, http.StatusForbidden, "auth.session_expired")
				return
			}
			if !current || c.Request.Context().Err() != nil {
				unavailable(c)
				return
			}
			c.Header(checkoutAnalyticsProjectHeader, project)
			success(c, http.StatusOK, result)
		})
	})
}
