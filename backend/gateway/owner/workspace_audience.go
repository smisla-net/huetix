package owner

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

const AudienceSchema = workspaceAudienceSchema + `
CREATE TABLE huetix_coss.checkout_request_days (
 project_id text NOT NULL REFERENCES huetix_m0.projects(id),
 utc_day date NOT NULL,
 requests bigint NOT NULL CHECK (requests > 0),
 PRIMARY KEY(project_id,utc_day));
GRANT SELECT,INSERT,UPDATE(requests) ON huetix_coss.checkout_request_days TO huetix_runtime;
`

const countCheckoutBrandRead = `
WITH enabled AS (
 SELECT scope FROM huetix_coss.preferences
 WHERE scope=$1 AND section='profile' AND settings->'audience'='true'::jsonb
 FOR SHARE
)
INSERT INTO huetix_coss.checkout_request_days(project_id,utc_day,requests)
SELECT scope,(statement_timestamp() AT TIME ZONE 'UTC')::date,1 FROM enabled
ON CONFLICT(project_id,utc_day) DO UPDATE SET requests=checkout_request_days.requests+1`

// The counter records requests reaching the first-party checkout brand route.
// It receives a project key only and intentionally keeps no buyer identifier.
func (s *Service) recordCheckoutBrandRead(c *gin.Context, project string) {
	if c.Request.Method != http.MethodGet || c.GetHeader("Sec-Fetch-Site") != "same-origin" ||
		c.GetHeader("Sec-Fetch-Dest") != "empty" || c.GetHeader("Sec-GPC") == "1" || c.GetHeader("DNT") == "1" {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 100*time.Millisecond)
	defer cancel()
	// Statistics are best effort. Their availability cannot prevent checkout.
	_, _ = s.db.ExecContext(ctx, countCheckoutBrandRead, project)
}

type checkoutRequestDay struct {
	Day      string `json:"day"`
	Requests string `json:"requests"`
}

func (s *Service) workspaceAudience(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	var req struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if !decodeBounded(c, &req, 256) || !workspaceReportDays(req.From, req.To) {
		invalid(c)
		return
	}
	project := c.Param("project_id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, `
WITH profile AS (SELECT EXISTS(SELECT 1 FROM huetix_coss.preferences
 WHERE scope=$1 AND section='profile' AND settings->'audience'='true'::jsonb) AS enabled)
SELECT p.enabled,to_char(d.utc_day,'YYYY-MM-DD'),d.requests::text
FROM profile p LEFT JOIN huetix_coss.checkout_request_days d
 ON p.enabled AND d.project_id=$1 AND d.utc_day>=$2::date AND d.utc_day<$3::date
ORDER BY d.utc_day`, project, req.From, req.To)
	if err != nil {
		unavailable(c)
		return
	}
	defer rows.Close()
	enabled := false
	days := []checkoutRequestDay{}
	for rows.Next() {
		var day, count *string
		if rows.Scan(&enabled, &day, &count) != nil {
			unavailable(c)
			return
		}
		if day != nil && count != nil {
			days = append(days, checkoutRequestDay{Day: *day, Requests: *count})
		}
	}
	if rows.Err() != nil || rows.Close() != nil || ctx.Err() != nil {
		unavailable(c)
		return
	}
	if s.workspaceAccess(c) {
		success(c, http.StatusOK, gin.H{"project_id": project, "enabled": enabled, "from": req.From, "to": req.To, "days": days})
	}
}
