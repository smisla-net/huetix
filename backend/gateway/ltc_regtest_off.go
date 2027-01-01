//go:build !linux || !huetix_ltc_stock_regtest_fixture

package gateway

import (
	"database/sql"
	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

// No constructor, observer or route registration in the stock binary.
type LitecoinRegtestReviewAdmission struct{}

func (*LitecoinRegtestReviewAdmission) mount(gin.IRouter, *owner.Service, *sql.DB, HTTPConfig) {}
