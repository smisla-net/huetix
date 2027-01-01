package owner

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
)

func (s *Service) mountReceiver(g *gin.RouterGroup, path string, rail *utxo.Rail) {
	if !rail.Bound(s.db) {
		return
	}
	s.mountUTXOReport(g, rail)
	if rail.Automatic() {
		s.mountAutomatic(g, strings.TrimSuffix(path, "-address")+"-automatic", rail)
	}
	g.GET(path, noQuery, func(c *gin.Context) {
		ctx, id := c.Request.Context(), c.Param("project_id")
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			unavailable(c)
			return
		}
		defer tx.Rollback()
		switch err = s.authorizeProject(ctx, tx, c.Request, id); {
		case errors.Is(err, ErrNotFound):
			missing(c)
			return
		case errors.Is(err, ErrUnauthorized):
			failure(c, http.StatusForbidden, "auth.session_expired")
			return
		case err != nil:
			unavailable(c)
			return
		}
		wallet, err := rail.Wallet(ctx, tx, id)
		if err != nil || tx.Rollback() != nil {
			unavailable(c)
			return
		}
		if s.checkSetupSession(c) {
			success(c, 200, wallet)
		}
	})
	g.PUT(path, noQuery, func(c *gin.Context) {
		var req struct {
			Address string `json:"address"`
		}
		if !decode(c, &req) {
			invalid(c)
			return
		}
		tx, ok := s.beginProjectWrite(c)
		if !ok {
			return
		}
		defer tx.Rollback()
		id := c.Param("project_id")
		switch rail.Save(c.Request.Context(), tx, id, req.Address) {
		case utxo.ErrInvalid:
			invalid(c)
		case utxo.ErrConflict:
			failure(c, 409, "address_already_assigned")
		case nil:
			if s.commitSetupWrite(c, tx) {
				success(c, 200, gin.H{"project_id": id, "saved": true})
			}
		default:
			unavailable(c)
		}
	})
}

func (s *Service) mountAutomatic(g *gin.RouterGroup, path string, rail *utxo.Rail) {
	g.GET(path, noQuery, func(c *gin.Context) {
		id, ctx := c.Param("project_id"), c.Request.Context()
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			unavailable(c)
			return
		}
		defer tx.Rollback()
		switch err = s.authorizeProject(ctx, tx, c.Request, id); {
		case errors.Is(err, ErrNotFound):
			missing(c)
			return
		case errors.Is(err, ErrUnauthorized):
			failure(c, http.StatusForbidden, "auth.session_expired")
			return
		case err != nil:
			unavailable(c)
			return
		}
		settings, err := rail.Settings(ctx, tx, id)
		if err != nil || tx.Rollback() != nil {
			unavailable(c)
			return
		}
		if s.checkSetupSession(c) {
			success(c, http.StatusOK, settings)
		}
	})
	g.PUT(path, noQuery, func(c *gin.Context) {
		var change utxo.AutomaticChange
		if !decode(c, &change) {
			invalid(c)
			return
		}
		tx, ok := s.beginProjectWrite(c)
		if !ok {
			return
		}
		defer tx.Rollback()
		settings, err := rail.SaveSettings(c.Request.Context(), tx, c.Param("project_id"), change)
		switch err {
		case utxo.ErrInvalid:
			invalid(c)
		case utxo.ErrConflict:
			failure(c, http.StatusConflict, "address_already_assigned")
		case nil:
			if s.commitSetupWrite(c, tx) {
				success(c, http.StatusOK, settings)
			}
		default:
			unavailable(c)
		}
	})
}
