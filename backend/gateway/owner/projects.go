package owner

import (
	"database/sql"
	"errors"
	"github.com/jackc/pgx/v5/pgconn"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
)

type projectData struct {
	ID    string `json:"project_id"`
	Name  string `json:"name"`
	State string `json:"state"`
}

func (s *Service) projects(c *gin.Context) {
	rows, err := s.db.QueryContext(c.Request.Context(), `
        SELECT id, name FROM huetix_m0.projects WHERE owner_username=$1 ORDER BY id COLLATE "C"
    `, s.config.Username)
	if err != nil {
		unavailable(c)
		return
	}
	defer rows.Close()
	items := []projectData{}
	for rows.Next() {
		item := projectData{State: "active"}
		if rows.Scan(&item.ID, &item.Name) != nil {
			unavailable(c)
			return
		}
		items = append(items, item)
	}
	if rows.Err() != nil {
		unavailable(c)
		return
	}
	success(c, http.StatusOK, gin.H{"items": items})
}

func (s *Service) createProject(c *gin.Context) {
	var req struct {
		Name string `json:"name"`
	}
	if !decode(c, &req) || !displayText(req.Name, 128) {
		invalid(c)
		return
	}
	id, err := randomID("prj_", 16)
	if err != nil {
		unavailable(c)
		return
	}
	ctx := c.Request.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	if !s.checkSetupSessionWith(c, tx) {
		return
	}
	_, err = tx.ExecContext(ctx, `
        INSERT INTO huetix_m0.projects (id, owner_username, name) VALUES ($1, $2, $3)
    `, id, s.config.Username, req.Name)
	if err != nil {
		unavailable(c)
		return
	}
	if s.config.Sources != nil && s.config.CheckoutOrigin != "" && s.initLocalProject(ctx, tx, id) != nil {
		unavailable(c)
		return
	}
	if !s.commitSetupWrite(c, tx) {
		return
	}
	success(c, http.StatusCreated, projectData{ID: id, Name: req.Name, State: "active"})
}

func (s *Service) checkSetupSession(c *gin.Context) bool {
	return s.checkSetupSessionWith(c, s.db)
}

func (s *Service) checkSetupSessionWith(c *gin.Context, query ownerProjectQuery) bool {
	if _, ok := s.sessionWith(c.Request, true, query); !ok {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return false
	}
	return true
}

// A statement may have waited for a lock even after it obtained the project.
// Recheck the admitting session before making any setup changes durable.
func (s *Service) commitSetupWrite(c *gin.Context, tx *sql.Tx) bool {
	if !s.checkSetupSessionWith(c, tx) {
		return false
	}
	if tx.Commit() != nil {
		unavailable(c)
		return false
	}
	return true
}

func (s *Service) ownsProject(c *gin.Context) bool {
	switch err := s.AuthorizeOwner(c.Request, c.Param("project_id")); {
	case err == nil:
		return true
	case errors.Is(err, ErrNotFound):
		missing(c)
	default:
		unavailable(c)
	}
	return false
}

// beginProjectWrite takes the project row before recipients, credentials or
// callbacks. This is also the lock ordering taken by invoice allocation.
func (s *Service) beginProjectWrite(c *gin.Context) (*sql.Tx, bool) {
	id := c.Param("project_id")
	if !projectPattern.MatchString(id) {
		missing(c)
		return nil, false
	}
	ctx := c.Request.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err == nil {
		var got string
		err = tx.QueryRowContext(ctx, `
            SELECT id FROM huetix_m0.projects WHERE id=$1 AND owner_username=$2 FOR UPDATE
        `, id, s.config.Username).Scan(&got)
	}
	if err != nil {
		if tx != nil {
			_ = tx.Rollback()
		}
		if errors.Is(err, sql.ErrNoRows) {
			missing(c)
		} else {
			unavailable(c)
		}
		return nil, false
	}
	if !s.checkSetupSessionWith(c, tx) {
		_ = tx.Rollback()
		return nil, false
	}
	return tx, true
}

func (s *Service) currentAddress(c *gin.Context) {
	if !s.ownsProject(c) {
		return
	}
	var address string
	err := s.db.QueryRowContext(c.Request.Context(), `
        SELECT COALESCE(current_address, '') FROM huetix_m0.projects WHERE id=$1
    `, c.Param("project_id")).Scan(&address)
	if err != nil {
		unavailable(c)
		return
	}
	success(c, http.StatusOK, gin.H{"address": address})
}

func (s *Service) setAddress(c *gin.Context) {
	var req struct {
		Address string `json:"address"`
	}
	if !decode(c, &req) {
		invalid(c)
		return
	}
	address, ok := normalizeAddress(req.Address)
	if !ok {
		invalid(c)
		return
	}
	tx, ok := s.beginProjectWrite(c)
	if !ok {
		return
	}
	defer tx.Rollback()
	ctx := c.Request.Context()
	id := c.Param("project_id")
	_, err := tx.ExecContext(ctx, `
        INSERT INTO huetix_m0.recipients (address, project_id) VALUES ($1,$2)
        ON CONFLICT (address) DO NOTHING
    `, address, id)
	if err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.ConstraintName == "evm_address_historical_owner" {
			failure(c, http.StatusConflict, "address_already_assigned")
			return
		}
		unavailable(c)
		return
	}
	var assigned string
	err = tx.QueryRowContext(ctx, `SELECT project_id FROM huetix_m0.recipients WHERE address=$1`, address).Scan(&assigned)
	if err != nil {
		unavailable(c)
		return
	}
	if assigned != id {
		failure(c, http.StatusConflict, "address_already_assigned")
		return
	}
	updated, err := tx.ExecContext(ctx, `UPDATE huetix_m0.projects SET current_address=$2 WHERE id=$1 AND current_address IS DISTINCT FROM $2`, id, address)
	if err == nil && s.config.WorkspaceBSC != nil {
		var n int64
		if n, err = updated.RowsAffected(); err == nil && n > 0 {
			err = bscsettings.ChangedTarget(ctx, tx, id)
		}
	}
	if err != nil {
		unavailable(c)
		return
	}
	if !s.commitSetupWrite(c, tx) {
		return
	}
	success(c, http.StatusOK, gin.H{"address": address})
}

type walletItem struct {
	Address string `json:"address"`
	Label   string `json:"label"`
	Network string `json:"network"`
	State   string `json:"state"`
}

type walletPage struct {
	ProjectID string       `json:"project_id"`
	Items     []walletItem `json:"items"`
	Next      string       `json:"next_cursor,omitempty"`
}

func (s *Service) wallets(c *gin.Context) {
	if c.Request.URL.ForceQuery {
		invalid(c)
		return
	}
	if !s.ownsProject(c) {
		return
	}
	cursor := ""
	if raw := c.Request.URL.RawQuery; raw != "" {
		candidate, ok := strings.CutPrefix(raw, "after=")
		bound, canonical := normalizeAddress(candidate)
		if !ok || !canonical || bound != candidate {
			invalid(c)
			return
		}
		cursor = bound
	}
	id := c.Param("project_id")
	rows, err := s.db.QueryContext(c.Request.Context(), `
        SELECT r.address, COALESCE(r.address=p.current_address,false)
        FROM huetix_m0.recipients r
        JOIN huetix_m0.projects p ON p.id=r.project_id
        WHERE r.project_id=$1 AND r.address COLLATE "C" > $2
        ORDER BY r.address COLLATE "C" LIMIT 51
    `, id, cursor)
	if err != nil {
		unavailable(c)
		return
	}
	defer rows.Close()
	result := walletPage{ProjectID: id, Items: []walletItem{}}
	for rows.Next() {
		item := walletItem{Label: "BSC USDT", Network: "bsc", State: "retired"}
		var active bool
		if rows.Scan(&item.Address, &active) != nil {
			unavailable(c)
			return
		}
		if len(result.Items) == 50 {
			result.Next = result.Items[49].Address
			break
		}
		if active {
			item.State = "active"
		}
		result.Items = append(result.Items, item)
	}
	if rows.Err() != nil {
		unavailable(c)
		return
	}
	success(c, http.StatusOK, result)
}
