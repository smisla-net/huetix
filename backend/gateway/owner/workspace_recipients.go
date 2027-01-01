package owner

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/gin-gonic/gin"
)

// All methods on one network use the same permanent project recipient.
// Return the saved display form, including the historical addresses that
// must still be observed for outstanding invoices. Never expose other scopes.
func (s *Service) recipientHistory(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	var r struct {
		Network string `json:"network"`
		Offset  int    `json:"offset"`
	}
	if !decodeBounded(c, &r, 256) || r.Offset < 0 || r.Offset%50 != 0 || !oneOf(r.Network, "bsc", "ton", "tron", "ethereum") {
		invalid(c)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), merchantReportBudget)
	defer cancel()
	var raw json.RawMessage
	err := s.db.QueryRowContext(ctx, `
 WITH p AS (SELECT * FROM huetix_m0.projects WHERE id=$1 AND owner_username=$2),
 recipients(address,active) AS (
  SELECT x.address,x.address=p.current_address FROM p JOIN huetix_m0.recipients x ON x.project_id=p.id WHERE $3='bsc'
  UNION ALL SELECT x.friendly,x.owner_raw=p.current_ton_owner_raw FROM p JOIN huetix_m0.ton_owners x ON x.project_id=p.id WHERE $3='ton'
  UNION ALL SELECT x.recipient_base58,x.recipient_hex=p.current_tron_recipient FROM p JOIN huetix_m0.tron_recipients x ON x.project_id=p.id WHERE $3='tron'
  UNION ALL SELECT x.recipient_display,x.recipient_hex=p.current_eth_recipient FROM p JOIN huetix_m0.eth_recipients x ON x.project_id=p.id WHERE $3='ethereum'
 )
 SELECT json_build_object('network',$3::text,'total',(SELECT count(*) FROM recipients),
 'items',ARRAY(SELECT row_to_json(a) FROM (
  SELECT address,coalesce(active,false) AS active FROM recipients ORDER BY 2 DESC,1 LIMIT 50 OFFSET $4
 ) a)) FROM p`, c.Param("project_id"), s.config.Username, r.Network, r.Offset).Scan(&raw)
	if err == sql.ErrNoRows {
		missing(c)
		return
	}
	if err != nil {
		unavailable(c)
		return
	}
	if s.workspaceAccess(c) {
		success(c, 200, raw)
	}
}
