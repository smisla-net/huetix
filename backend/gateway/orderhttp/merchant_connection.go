package orderhttp

import (
	"context"
	"crypto/subtle"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	merchantConnectionPath        = "/api/merchant/v1/connection"
	merchantExpectedProjectHeader = "X-Huetix-Expected-Project"
)

// merchantConnection confirms a caller-selected expectation using the existing
// read bearer. The header cannot select a project or grant any authority.
func (h *Handler) merchantConnection(c *gin.Context) {
	privacy(c)
	r := c.Request
	if r.Method != http.MethodGet || !h.admit(r, h.config.CheckoutOrigin, false) ||
		r.ContentLength != 0 || len(r.TransferEncoding) != 0 || h.config.MerchantReadProject == nil {
		c.Status(http.StatusNotFound)
		return
	}
	expected := headerValues(r.Header, merchantExpectedProjectHeader)
	token, ok := bearer(r.Header)
	if !ok || len(expected) != 1 || !projectPattern.MatchString(expected[0]) {
		c.Status(http.StatusNotFound)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	project, err := h.config.MerchantReadProject(ctx, token)
	if err != nil || ctx.Err() != nil || subtle.ConstantTimeCompare([]byte(project), []byte(expected[0])) != 1 {
		c.Status(http.StatusNotFound)
		return
	}
	c.JSON(http.StatusOK, gin.H{"same_project": true})
}
