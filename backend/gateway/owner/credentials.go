package owner

import (
	"crypto/sha256"
	"net/http"

	"github.com/gin-gonic/gin"
)

func scopes(values []string) (create, read, ok bool) {
	if values == nil {
		return true, true, true
	}
	for _, v := range values {
		switch {
		case v == "orders:create" && !create:
			create = true
		case v == "orders:read" && !read:
			read = true
		default:
			return false, false, false
		}
	}
	return create, read, create || read
}

func (s *Service) issueCredential(c *gin.Context) {
	var req struct {
		Label  string   `json:"label"`
		Scopes []string `json:"scopes"`
	}
	if !decode(c, &req) || !displayText(req.Label, 64) {
		invalid(c)
		return
	}
	create, read, ok := scopes(req.Scopes)
	if !ok {
		invalid(c)
		return
	}
	id, err := randomID("key_", 16)
	if err != nil {
		unavailable(c)
		return
	}
	token, err := newMerchantToken()
	if err != nil {
		unavailable(c)
		return
	}
	tx, ok := s.beginProjectWrite(c)
	if !ok {
		return
	}
	defer tx.Rollback()
	digest := sha256.Sum256([]byte(token))
	_, err = tx.ExecContext(c.Request.Context(), `
        INSERT INTO huetix_m0.merchant_credentials(id,project_id,label,token_hash,can_create,can_read)
        VALUES ($1,$2,$3,$4,$5,$6)
    `, id, c.Param("project_id"), req.Label, digest[:], create, read)
	if err != nil {
		unavailable(c)
		return
	}
	if !s.commitSetupWrite(c, tx) {
		return
	}
	success(c, http.StatusCreated, gin.H{"id": id, "label": req.Label, "secret": token})
}

type credentialInfo struct {
	ID     string   `json:"id"`
	Label  string   `json:"label"`
	State  string   `json:"state"`
	Scopes []string `json:"scopes"`
}

func (s *Service) listCredentials(c *gin.Context) {
	if !s.ownsProject(c) {
		return
	}
	rows, err := s.db.QueryContext(c.Request.Context(), `
        SELECT id,label,revoked_at IS NULL,can_create,can_read
        FROM huetix_m0.merchant_credentials WHERE project_id=$1 ORDER BY id COLLATE "C"
    `, c.Param("project_id"))
	if err != nil {
		unavailable(c)
		return
	}
	defer rows.Close()
	items := []credentialInfo{}
	for rows.Next() {
		item := credentialInfo{State: "revoked"}
		var active, create, read bool
		if rows.Scan(&item.ID, &item.Label, &active, &create, &read) != nil {
			unavailable(c)
			return
		}
		if active {
			item.State = "active"
		}
		if create {
			item.Scopes = append(item.Scopes, "orders:create")
		}
		if read {
			item.Scopes = append(item.Scopes, "orders:read")
		}
		items = append(items, item)
	}
	if rows.Err() != nil {
		unavailable(c)
		return
	}
	success(c, http.StatusOK, gin.H{"items": items})
}

func (s *Service) revokeCredential(c *gin.Context) {
	id := c.Param("credential_id")
	if !credentialPattern.MatchString(id) {
		missing(c)
		return
	}
	tx, ok := s.beginProjectWrite(c)
	if !ok {
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(c.Request.Context(), `
        UPDATE huetix_m0.merchant_credentials SET revoked_at=COALESCE(revoked_at,CURRENT_TIMESTAMP)
        WHERE id=$1 AND project_id=$2
    `, id, c.Param("project_id"))
	if err != nil {
		unavailable(c)
		return
	}
	n, err := res.RowsAffected()
	if err != nil {
		unavailable(c)
		return
	}
	if n == 0 {
		missing(c)
		return
	}
	if !s.commitSetupWrite(c, tx) {
		return
	}
	success(c, http.StatusOK, gin.H{"id": id, "state": "revoked"})
}
