package owner

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/gin-gonic/gin"
)

func (s *Service) staffSupport(c *gin.Context) {
	var req struct {
		Key string `json:"key"`
		chatInput
	}
	if !s.admitted(c.Request) || c.GetHeader("Cookie") != "" ||
		!decodeBounded(c, &req, 320000) || len(req.Key) != 71 ||
		req.Device != "" || !oneOf(req.Action, "inbox", "read", "send") {
		invalid(c)
		return
	}
	if req.Action == "inbox" {
		if req.RequestID != "" || req.ID != "" || req.Text != "" || req.Photo != "" {
			invalid(c)
			return
		}
	} else if len(req.ID) != 36 || !req.valid() {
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
	if grant.Role == "viewer" {
		failure(c, 403, "staff.support_access_denied")
		return
	}
	if req.Action == "inbox" {
		s.staffInbox(c, ctx, tx, grant.Project)
		return
	}
	var closed bool
	err = tx.QueryRowContext(ctx, `
		SELECT closed FROM huetix_coss.conversations WHERE id=$1 AND project_id=$2 FOR UPDATE
	`, req.ID, grant.Project).Scan(&closed)
	if errors.Is(err, sql.ErrNoRows) {
		missing(c)
		return
	}
	if err != nil {
		unavailable(c)
		return
	}
	if req.Action == "send" && (closed || !addChat(ctx, tx, req.ID, false, req.chatInput)) {
		failure(c, 409, "staff.message_not_saved")
		return
	}
	history, err := chatHistory(ctx, tx, req.ID, false)
	if err != nil || tx.Commit() != nil {
		unavailable(c)
		return
	}
	success(c, 200, gin.H{"messages": history, "closed": closed})
}

func (s *Service) staffInbox(c *gin.Context, ctx context.Context, tx *sql.Tx, project string) {
	rows, err := tx.QueryContext(ctx, `
		SELECT t.id,t.trade,t.closed,t.touched,
		       (SELECT count(*) FROM huetix_coss.messages m WHERE m.conversation=t.id AND m.buyer AND NOT m.seen),
		       COALESCE((SELECT m.body FROM huetix_coss.messages m WHERE m.conversation=t.id ORDER BY m.id DESC LIMIT 1),'')
		FROM huetix_coss.conversations t WHERE t.project_id=$1 ORDER BY t.touched DESC,t.id LIMIT 100
	`, project)
	if err != nil {
		unavailable(c)
		return
	}
	defer rows.Close()
	threads := []gin.H{}
	for rows.Next() {
		var id, trade, last string
		var closed bool
		var touched time.Time
		var unread int
		if err = rows.Scan(&id, &trade, &closed, &touched, &unread, &last); err != nil {
			unavailable(c)
			return
		}
		threads = append(threads, gin.H{"id": id, "trade": trade, "last": last, "unread": unread, "closed": closed, "touched": touched})
	}
	if rows.Err() != nil || rows.Close() != nil || tx.Commit() != nil {
		unavailable(c)
		return
	}
	success(c, 200, threads)
}
