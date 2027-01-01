package owner

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/coresources"
)

func (s *Service) readCoreSource(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	state, err := s.config.Sources.Core.Read(c.Request.Context(), c.Param("network"))
	if err != nil {
		sourceError(c, err)
		return
	}
	if s.installationOwner(c) {
		success(c, http.StatusOK, state)
	}
}

func (s *Service) checkCoreSource(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	var req coresources.Check
	if !decodeBounded(c, &req, 8192) {
		invalid(c)
		return
	}
	height, err := s.config.Sources.Core.Check(c.Request.Context(), c.Param("network"), req)
	if err != nil {
		sourceError(c, err)
		return
	}
	if s.installationOwner(c) {
		success(c, http.StatusOK, gin.H{"verified": true, "height": height})
	}
}

func (s *Service) saveCoreSource(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	var req coresources.Change
	if !decodeBounded(c, &req, 8192) {
		invalid(c)
		return
	}
	ctx := c.Request.Context()
	save, resume, err := s.config.Sources.Core.Prepare(ctx, c.Param("network"), req)
	if err != nil {
		sourceError(c, err)
		return
	}
	defer resume()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	if err = save(tx); err != nil {
		sourceError(c, err)
		return
	}
	if s.commitSetupWrite(c, tx) {
		success(c, http.StatusOK, gin.H{"saved": true})
	}
}
