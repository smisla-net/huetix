package owner

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"time"

	"github.com/gin-gonic/gin"
)

const StaffSchema = `
 CREATE TABLE huetix_coss.staff_access (
 id text PRIMARY KEY, project_id text NOT NULL REFERENCES huetix_m0.projects(id),
 issuer text NOT NULL, label text NOT NULL, digest bytea NOT NULL UNIQUE,
 role text NOT NULL DEFAULT 'viewer' CHECK (role IN ('viewer','support','operator')),
 expires_at timestamptz NOT NULL DEFAULT(clock_timestamp()+interval '24 hours'),
 revoked boolean NOT NULL DEFAULT false);
 GRANT SELECT,INSERT,UPDATE(revoked) ON huetix_coss.staff_access TO huetix_runtime;
`

func (s *Service) staff(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	ctx := c.Request.Context()
	if c.Request.Method == "GET" {
		rows, err := s.db.QueryContext(ctx, `SELECT a.id,p.id,p.name,a.label,a.role,a.expires_at,coalesce(v.revision,0),coalesce(v.settings->'read'='true'::jsonb,false) FROM huetix_coss.staff_access a JOIN huetix_m0.projects p ON (p.id,p.owner_username)=(a.project_id,a.issuer)
 LEFT JOIN huetix_coss.preferences v ON v.scope=a.project_id AND v.section='staff-integration:'||a.id
  WHERE a.issuer=$1 AND NOT a.revoked AND a.expires_at>clock_timestamp() ORDER BY a.expires_at DESC`, s.config.Username)
		if err != nil {
			unavailable(c)
			return
		}
		defer rows.Close()
		list := []gin.H{}
		for rows.Next() {
			var id, projectID, name, label, role string
			var expiry time.Time
			var revision int64
			var integration bool
			if rows.Scan(&id, &projectID, &name, &label, &role, &expiry, &revision, &integration) != nil {
				unavailable(c)
				return
			}
			list = append(list, gin.H{"id": id, "project": name, "project_id": projectID, "name": label, "role": role, "expires": expiry, "integration_read": integration, "access_revision": revision})
		}
		if rows.Err() != nil {
			unavailable(c)
			return
		}
		rows.Close()
		if s.installationOwner(c) {
			success(c, 200, list)
		}
		return
	}
	var req struct {
		Project     string `json:"project"`
		Name        string `json:"name"`
		Access      string `json:"access"`
		Integration *bool  `json:"integration_read"`
		Revision    int64  `json:"access_revision"`
		Revoke      string `json:"revoke"`
		Role        string `json:"role"`
	}
	if !decode(c, &req) {
		invalid(c)
		return
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	if req.Access != "" {
		if req.Integration == nil || req.Revoke != "" || req.Name != "" || req.Role != "" || req.Revision < 0 || !projectPattern.MatchString(req.Project) {
			invalid(c)
			return
		}
		if s.setIntegrationRead(c, tx, req.Project, req.Access, req.Revision, *req.Integration) && s.commitSetupWrite(c, tx) {
			success(c, 200, gin.H{"updated": true})
		}
		return
	}
	if req.Revision != 0 || req.Revoke != "" && req.Integration != nil {
		invalid(c)
		return
	}
	if req.Revoke != "" {
		res, err := tx.ExecContext(ctx, `UPDATE huetix_coss.staff_access SET revoked=true WHERE id=$1 AND issuer=$2`, req.Revoke, s.config.Username)
		if err != nil {
			unavailable(c)
			return
		}
		n, _ := res.RowsAffected()
		if n != 1 {
			missing(c)
			return
		}
		if s.commitSetupWrite(c, tx) {
			success(c, 200, gin.H{"revoked": true})
		}
		return
	}
	if req.Role == "" {
		req.Role = "viewer"
	}
	if !oneOf(req.Role, "viewer", "support", "operator") || !displayText(req.Name, 64) || !projectPattern.MatchString(req.Project) {
		invalid(c)
		return
	}
	id, err := randomID("view_", 16)
	if err != nil {
		unavailable(c)
		return
	}
	key, err := randomID("hxview_", 32)
	if err != nil {
		unavailable(c)
		return
	}
	digest := sha256.Sum256([]byte(key))
	var project string
	err = tx.QueryRowContext(ctx, `SELECT name FROM huetix_m0.projects WHERE id=$1 AND owner_username=$2 FOR UPDATE`, req.Project, s.config.Username).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		missing(c)
		return
	}
	if err != nil {
		unavailable(c)
		return
	}
	var duplicate bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM huetix_coss.staff_access
		WHERE issuer=$1 AND project_id=$2 AND lower(label)=lower($3) AND NOT revoked AND expires_at>clock_timestamp())`,
		s.config.Username, req.Project, req.Name).Scan(&duplicate)
	if err != nil {
		unavailable(c)
		return
	}
	if duplicate {
		failure(c, 409, "staff.duplicate")
		return
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_coss.staff_access(id,project_id,issuer,label,digest,role) VALUES($1,$2,$3,$4,$5,$6)`, id, req.Project, s.config.Username, req.Name, digest[:], req.Role); err != nil {
		unavailable(c)
		return
	}
	if req.Integration != nil && *req.Integration && !s.setIntegrationRead(c, tx, req.Project, id, 0, true) {
		return
	}
	if s.commitSetupWrite(c, tx) {
		success(c, 200, gin.H{"key": key})
	}
}

// Separate read-only capability. No owner cookie, project selector or admin session.
func (s *Service) staffOrders(c *gin.Context) {
	var req struct {
		Key   string `json:"key"`
		Query string `json:"query"`
	}
	if !s.admitted(c.Request) || c.GetHeader("Cookie") != "" || !decode(c, &req) || len(req.Key) != 71 || len(req.Query) > 128 {
		invalid(c)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	grant, ok := s.staffGrant(c, ctx, tx, req.Key)
	if !ok {
		return
	}
	if grant.Role == "support" {
		if req.Query != "" {
			failure(c, 403, "staff.order_access_denied")
			return
		}
		if tx.Commit() != nil {
			unavailable(c)
			return
		}
		success(c, 200, gin.H{"name": grant.ProjectName, "role": grant.Role, "integration_revision": grant.Integration, "orders": []gin.H{}})
		return
	}
	rows, err := tx.QueryContext(ctx, `SELECT trade_id,external_order_id,price_usd::text,method,status,created_at,expires_at,trunc(raw)::text,coalesce(trim_scale(adjustment)::text,'') FROM (
 SELECT trade_id,external_order_id,price_usd,method,
   CASE WHEN status='waiting' AND expires_at<=statement_timestamp() THEN 'expired' ELSE status END AS status,
   created_at,expires_at,payable_raw raw,
   CASE WHEN method='usdt.bep20' AND adjustment_usdt>0 THEN adjustment_usdt END AS adjustment
 FROM huetix_m0.orders WHERE project_id=$1 AND price_usd IS NOT NULL
 UNION ALL SELECT i.trade_id,i.external_order_id,i.price_usd,i.method,CASE WHEN b.trade_id IS NOT NULL THEN 'paid' ELSE 'not_booked' END,i.created_at,i.expires_at,i.atoms,NULL::numeric
 FROM huetix_utxo.invoices i LEFT JOIN huetix_utxo.callback_outbox b ON b.trade_id=i.trade_id WHERE i.project_id=$1
 ) o WHERE $2='' OR strpos(lower(trade_id),lower($2))>0 OR strpos(lower(external_order_id),lower($2))>0 ORDER BY created_at DESC,trade_id LIMIT 100`, grant.Project, req.Query)
	if err != nil {
		unavailable(c)
		return
	}
	defer rows.Close()
	orders := []gin.H{}
	for rows.Next() {
		var trade, ref, usd, method, state, raw, adjustment string
		var created, expires time.Time
		if rows.Scan(&trade, &ref, &usd, &method, &state, &created, &expires, &raw, &adjustment) != nil {
			unavailable(c)
			return
		}
		// Staff see billing facts for their project, never a receiver address,
		// payment link, customer data or credentials. Keep atomic units exact.
		row := gin.H{"trade": trade, "ref": ref, "usd": usd, "method": method, "state": state, "created": created, "expires": expires}
		places := reportRails[method].decimals
		if method == "bitcoin.btc" || method == "litecoin.ltc" {
			places = 8
		}
		if amount, ok := reportDecimal(raw, places); ok {
			row["amount"] = amount
		}
		if adjustment != "" {
			row["adjustment"] = adjustment
		}
		orders = append(orders, row)
	}
	if rows.Err() != nil || tx.Commit() != nil {
		unavailable(c)
		return
	}
	success(c, 200, gin.H{"name": grant.ProjectName, "role": grant.Role, "integration_revision": grant.Integration, "orders": orders})
}

type workspaceStaffGrant struct {
	Integration int64
	Project     string
	ProjectName string
	Role        string
}

// Revocation and mutations serialize on this row. The caller must use this
// transaction for all reads and writes that depend on the capability.
func (s *Service) staffGrant(c *gin.Context, ctx context.Context, tx *sql.Tx, key string) (workspaceStaffGrant, bool) {
	digest := sha256.Sum256([]byte(key))
	var grant workspaceStaffGrant
	var id string
	err := tx.QueryRowContext(ctx, `
		SELECT p.id,p.name,a.role,a.id
		FROM huetix_coss.staff_access a
		JOIN huetix_m0.projects p ON (p.id,p.owner_username)=(a.project_id,a.issuer)
		WHERE a.digest=$1 AND a.issuer=$2 AND a.expires_at>clock_timestamp() AND NOT a.revoked
		FOR SHARE OF a
	`, digest[:], s.config.Username).Scan(&grant.Project, &grant.ProjectName, &grant.Role, &id)
	if errors.Is(err, sql.ErrNoRows) {
		failure(c, 403, "access_expired")
		return workspaceStaffGrant{}, false
	}
	if err != nil {
		unavailable(c)
		return workspaceStaffGrant{}, false
	}
	if err = tx.QueryRowContext(ctx, `SELECT coalesce((SELECT revision FROM huetix_coss.preferences WHERE scope=$1 AND section='staff-integration:'||$2 AND settings->'read'='true'::jsonb),0)`, grant.Project, id).Scan(&grant.Integration); err != nil {
		unavailable(c)
		return workspaceStaffGrant{}, false
	}
	return grant, true
}
