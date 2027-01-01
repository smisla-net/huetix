package owner

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/gin-gonic/gin"
)

// No permission row means no access, including keys issued before this feature.
// Never bind permissions to a display name or to an entire staff role.
func (s *Service) setIntegrationRead(c *gin.Context, tx *sql.Tx, project, id string, revision int64, enabled bool) bool {
	ctx := c.Request.Context()
	var locked string
	err := tx.QueryRowContext(ctx, `SELECT a.id FROM huetix_coss.staff_access a JOIN huetix_m0.projects p
 ON (a.project_id,a.issuer)=(p.id,p.owner_username)
 WHERE a.id=$1 AND a.project_id=$2 AND a.issuer=$3 AND NOT a.revoked AND a.expires_at>clock_timestamp() FOR UPDATE OF a`, id, project, s.config.Username).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		missing(c)
		return false
	}
	if err != nil {
		unavailable(c)
		return false
	}
	var next int64
	err = tx.QueryRowContext(ctx, `INSERT INTO huetix_coss.preferences(scope,section,revision,settings)
 SELECT $1,'staff-integration:'||$2,1,jsonb_build_object('read',$3::boolean)
 WHERE $4::bigint=0 OR EXISTS(SELECT FROM huetix_coss.preferences WHERE scope=$1 AND section='staff-integration:'||$2 AND revision=$4)
 ON CONFLICT(scope,section) DO UPDATE SET settings=excluded.settings,revision=preferences.revision+1,changed_at=clock_timestamp()
 WHERE preferences.revision=$4 RETURNING revision`, project, locked, enabled, revision).Scan(&next)
	if errors.Is(err, sql.ErrNoRows) {
		failure(c, 409, "staff.permissions_changed")
		return false
	}
	if err != nil {
		unavailable(c)
		return false
	}
	return true
}

// A separate read contract. Do not return even partial URLs, IDs, free-form
// key labels or any signing material. Never accept a project from the caller.
func (s *Service) staffIntegration(c *gin.Context) {
	var in struct {
		Key      string `json:"key"`
		Revision int64  `json:"revision"`
	}
	if !s.admitted(c.Request) || c.GetHeader("Cookie") != "" || !decode(c, &in) || len(in.Key) != 71 {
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
	grant, ok := s.staffGrant(c, ctx, tx, in.Key)
	if !ok {
		return
	}
	if grant.Integration == 0 || in.Revision != grant.Integration {
		failure(c, 403, "staff.integration_denied")
		return
	}
	var hook, ton bool
	var version int64
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(v.destination<>'',false),coalesce(v.version,0),coalesce(v.ton_profile='epusdt-ton-memo-v1',false)
 FROM huetix_m0.projects p LEFT JOIN huetix_m0.callback_versions v ON (p.id,p.callback_version)=(v.project_id,v.version)
 WHERE p.id=$1 AND p.owner_username=$2`, grant.Project, s.config.Username).Scan(&hook, &version, &ton); err != nil {
		unavailable(c)
		return
	}
	// The local receipt sink is a reserved callback version, even after an origin change.
	if version == 1 {
		var registry, local bool
		if err := tx.QueryRowContext(ctx, `SELECT to_regclass('huetix_coss.demo_local_projects') IS NOT NULL`).Scan(&registry); err != nil {
			unavailable(c)
			return
		}
		if registry {
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_coss.demo_local_projects WHERE project_id=$1 AND initial_version=$2)`, grant.Project, version).Scan(&local); err != nil {
				unavailable(c)
				return
			}
			if local {
				hook, version, ton = false, 0, false
			}
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT revoked_at IS NULL,can_read,can_create FROM huetix_m0.merchant_credentials
 WHERE project_id=$1 ORDER BY id COLLATE "C" LIMIT 1001`, grant.Project)
	if err != nil {
		unavailable(c)
		return
	}
	defer rows.Close()
	keys := []gin.H{}
	for rows.Next() {
		var active, read, create bool
		if rows.Scan(&active, &read, &create) != nil || len(keys) == 1000 {
			unavailable(c)
			return
		}
		keys = append(keys, gin.H{"active": active, "read": read, "create": create})
	}
	if rows.Err() != nil || tx.Commit() != nil {
		unavailable(c)
		return
	}
	success(c, 200, gin.H{"webhook": hook, "version": version, "ton_memo": ton, "keys": keys})
}
