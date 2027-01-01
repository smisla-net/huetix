package owner

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

type dashboardData struct {
	Period          string `json:"period"`
	OrdersTotal     int64  `json:"orders_total"`
	WaitingOrders   int64  `json:"waiting_orders"`
	PaidOrders      int64  `json:"paid_orders"`
	ExpiredOrders   int64  `json:"expired_orders"`
	CancelledOrders int64  `json:"cancelled_orders"`
	PaidUSDT        string `json:"paid_usdt"`
}

func (s *Service) dashboard(c *gin.Context) {
	if !s.ownsProject(c) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	projectID := c.Param("project_id")

	// Bind ownership to the aggregate snapshot as well as the initial access check.
	// Saved USDT values are exact multiples of 10^-18, so fixing the output scale
	// here preserves every base unit without narrowing the aggregate's precision.
	data := dashboardData{Period: "all_time"}
	err := s.db.QueryRowContext(ctx, `
		SELECT count(o.trade_id),
		       count(*) FILTER (WHERE o.status = 'waiting' AND o.expires_at > statement_timestamp()),
		       count(*) FILTER (WHERE o.status = 'paid'),
		       count(*) FILTER (WHERE o.status = 'expired' OR
		                             (o.status = 'waiting' AND o.expires_at <= statement_timestamp())),
		       count(*) FILTER (WHERE o.status = 'cancelled'),
		       trunc(coalesce(sum(o.payable_usdt) FILTER (WHERE o.status = 'paid'), 0), 18)::text
		FROM huetix_m0.projects p
		LEFT JOIN huetix_m0.orders o ON o.project_id = p.id AND o.chain_id=56
		WHERE p.id = $1 AND p.owner_username = $2
		GROUP BY p.id
	`, projectID, s.config.Username).Scan(&data.OrdersTotal, &data.WaitingOrders,
		&data.PaidOrders, &data.ExpiredOrders, &data.CancelledOrders, &data.PaidUSDT)
	// A delayed aggregate can outlive the owner's access. Refresh project
	// ownership and check the session again after the last database wait.
	if err == nil {
		err = s.authorizeProject(ctx, s.db, c.Request, projectID)
	}
	if _, ok := s.session(c.Request, true); !ok || errors.Is(err, ErrUnauthorized) {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, ErrNotFound) {
		missing(c)
		return
	}
	if err != nil {
		unavailable(c)
		return
	}
	success(c, http.StatusOK, data)
}
