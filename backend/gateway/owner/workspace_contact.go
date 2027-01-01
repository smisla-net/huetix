package owner

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"github.com/smisla-net/huetix/backend/gateway/linkv2"
	"net/http"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"
)

var contactTrade = regexp.MustCompile(`^[a-zA-Z0-9]{18}$`)
var contactKey = regexp.MustCompile(`^[0-9a-f]{64}$`)
var contactRequestID = regexp.MustCompile(`^[0-9a-f]{32}$`)
var contactConversationID = regexp.MustCompile(`^msg_[0-9a-f]{32}$`)

type chatInput struct {
	Device    string `json:"device"`
	ID        string `json:"id"`
	Text      string `json:"text"`
	Photo     string `json:"photo"`
	Action    string `json:"action"`
	RequestID string `json:"request_id"`
}

func (m *chatInput) valid() bool {
	if m.Action == "count" || m.Action == "read" || m.Action == "close" || m.Action == "open" {
		return m.Text == "" && m.Photo == "" && m.RequestID == ""
	}
	if m.Action != "send" || m.RequestID != "" && !contactRequestID.MatchString(m.RequestID) || (m.Text == "" && m.Photo == "") || (m.Text != "" && !displayText(m.Text, 1000)) {
		return false
	}
	var ok bool
	m.Photo, ok = cleanPhoto(m.Photo, 768)
	return ok && len(m.Photo) <= 300000
}
func chatHistory(ctx context.Context, tx *sql.Tx, id string, buyer bool) ([]gin.H, error) {
	result := []gin.H{}
	if _, err := tx.ExecContext(ctx, `UPDATE huetix_coss.messages SET seen=true WHERE conversation=$1 AND buyer<>$2 AND NOT seen`, id, buyer); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,buyer,body,photo,seen,sent,coalesce(client_message,'') FROM huetix_coss.messages WHERE conversation=$1 ORDER BY id LIMIT 100`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var n int64
		var guest, seen bool
		var body, photo, requestID string
		var sent time.Time
		if err = rows.Scan(&n, &guest, &body, &photo, &seen, &sent, &requestID); err != nil {
			return nil, err
		}
		item := gin.H{"id": n, "buyer": guest, "text": body, "photo": photo, "seen": seen, "sent": sent}
		if buyer == guest && requestID != "" {
			item["request_id"] = requestID
		}
		result = append(result, item)
	}
	return result, rows.Err()
}
func addChat(ctx context.Context, tx *sql.Tx, id string, buyer bool, req chatInput) bool {
	if !buyer && req.RequestID != "" {
		var same bool
		err := tx.QueryRowContext(ctx, `SELECT body=$3 AND photo=$4 FROM huetix_coss.messages WHERE conversation=$1 AND client_message=$2 AND NOT buyer`, id, req.RequestID, req.Text, req.Photo).Scan(&same)
		if !errors.Is(err, sql.ErrNoRows) {
			return err == nil && same
		}
	}
	var n, guests, totalBytes int
	err := tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE buyer),coalesce(sum(octet_length(photo)),0) FROM huetix_coss.messages WHERE conversation=$1`, id).Scan(&n, &guests, &totalBytes)
	if err != nil || n >= 100 || buyer && guests >= 40 || totalBytes+len(req.Photo) > 1<<20 {
		return false
	}
	if _, err = tx.ExecContext(ctx, `UPDATE huetix_coss.conversations SET touched=clock_timestamp() WHERE id=$1`, id); err != nil {
		return false
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO huetix_coss.messages(conversation,buyer,body,photo,client_message) VALUES($1,$2,$3,$4,nullif($5,''))`, id, buyer, req.Text, req.Photo, req.RequestID)
	return err == nil
}
func (s *Service) contact(c *gin.Context) {
	trade := c.Param("trade")
	host, ok := originHost(s.config.CheckoutOrigin)
	post := c.Request.Method == http.MethodPost
	if !ok || c.Request.Host != host || !contactTrade.MatchString(trade) || post && c.GetHeader("Origin") != s.config.CheckoutOrigin {
		c.Status(404)
		return
	}
	ctx := c.Request.Context()
	var scope string
	if s.db.QueryRowContext(ctx, `SELECT project_id FROM huetix_m0.orders WHERE trade_id=$1 UNION ALL SELECT project_id FROM huetix_utxo.invoices WHERE trade_id=$1`, trade).Scan(&scope) != nil {
		c.Status(404)
		return
	}
	p, _, err := readPrefs(ctx, s.db, scope, "profile")
	if err != nil {
		unavailable(c)
		return
	}
	if !post {
		if p.Audience {
			s.recordCheckoutBrandRead(c, scope)
		}
		// Only the public fields of this trade's selected route may reach a buyer.
		view := struct {
			publicBrand
			Description string        `json:"description,omitempty"`
			Quote       *linkv2.Quote `json:"quote,omitempty"`
		}{publicBrand: p.publicBrand}
		var merchant, help, linkID, format string
		var fixed sql.NullString
		err := s.db.QueryRowContext(ctx, `SELECT coalesce(details->>'merchant',''),coalesce(details->>'purpose',''),coalesce(details->>'support',''),id,coalesce(details->>'format',''),fixed_amount
   FROM huetix_m0.paylinks WHERE trade_id=$1 AND coalesce(routes->>selected_method,project_id)=$2`, trade, scope).Scan(&merchant, &view.Description, &help, &linkID, &format, &fixed)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			unavailable(c)
			return
		}
		if format != "" {
			view.Quote, err = linkv2.PublicQuote(ctx, s.db, linkID, format, fixed)
			if err != nil {
				unavailable(c)
				return
			}
		}
		if view.HidePurpose {
			view.Description = ""
		}
		if merchant != "" {
			view.Title = merchant
		}
		if help != "" {
			view.HelpURL = help
		}
		success(c, 200, view)
		return
	}
	var req chatInput
	if !p.Support {
		failure(c, http.StatusForbidden, "chat.disabled")
		return
	}
	if !decodeBounded(c, &req, 320000) || !contactKey.MatchString(req.Device) || !oneOf(req.Action, "read", "send", "count") || !req.valid() {
		invalid(c)
		return
	}
	digest := sha256.Sum256([]byte(trade + ":" + req.Device))
	if req.Action == "count" {
		var unread int
		err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM huetix_coss.conversations t
 JOIN huetix_coss.messages m ON m.conversation=t.id AND NOT m.buyer AND NOT m.seen
 WHERE t.trade=$1 AND t.project_id=$2 AND t.client=$3`, trade, scope, digest[:]).Scan(&unread)
		if err != nil {
			unavailable(c)
			return
		}
		success(c, 200, gin.H{"unread": unread})
		return
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	var id string
	var closed bool
	if req.Action == "send" {
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, trade); err != nil {
			unavailable(c)
			return
		}
		candidate, err := randomID("msg_", 16)
		if err != nil {
			unavailable(c)
			return
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_coss.conversations(id,project_id,trade,client)
 SELECT $1,$2,$3,$4 WHERE (SELECT count(*) FROM huetix_coss.conversations WHERE trade=$3)<4 ON CONFLICT DO NOTHING`, candidate, scope, trade, digest[:]); err != nil {
			unavailable(c)
			return
		}
	}
	err = tx.QueryRowContext(ctx, `SELECT id,closed FROM huetix_coss.conversations WHERE trade=$1 AND project_id=$2 AND client=$3 FOR UPDATE`, trade, scope, digest[:]).Scan(&id, &closed)
	if errors.Is(err, sql.ErrNoRows) && req.Action == "read" {
		success(c, 200, gin.H{"messages": []gin.H{}, "closed": false})
		return
	}
	if err != nil {
		unavailable(c)
		return
	}
	if req.Action == "send" {
		var priorText, priorPhoto string
		prior := false
		if req.RequestID != "" {
			err = tx.QueryRowContext(ctx, `SELECT body,photo FROM huetix_coss.messages WHERE conversation=$1 AND client_message=$2 AND buyer`, id, req.RequestID).Scan(&priorText, &priorPhoto)
			switch {
			case err == nil:
				prior = true
			case !errors.Is(err, sql.ErrNoRows):
				unavailable(c)
				return
			}
		}
		if prior && (priorText != req.Text || priorPhoto != req.Photo) {
			failure(c, http.StatusConflict, "chat.request_conflict")
			return
		}
		if !prior && (closed || !addChat(ctx, tx, id, true, req)) {
			failure(c, http.StatusConflict, "chat.message_not_saved")
			return
		}
	}
	history, err := chatHistory(ctx, tx, id, true)
	if err != nil || tx.Commit() != nil {
		unavailable(c)
		return
	}
	success(c, 200, gin.H{"messages": history, "closed": closed})
}
func (s *Service) inbox(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	var cursor struct {
		BeforeID      string    `json:"before_id"`
		BeforeTouched time.Time `json:"before_touched"`
	}
	if c.Request.Method == http.MethodPost && (!decode(c, &cursor) ||
		!contactConversationID.MatchString(cursor.BeforeID) || cursor.BeforeTouched.IsZero()) {
		invalid(c)
		return
	}
	rows, err := s.db.QueryContext(c.Request.Context(), `SELECT t.id,p.id,p.name,t.trade,t.closed,t.touched,
 (SELECT count(*) FROM huetix_coss.messages m WHERE m.conversation=t.id AND m.buyer AND NOT m.seen),
 last_message.body,NOT t.closed AND last_message.buyer,
 (SELECT min(m.sent) FROM huetix_coss.messages m WHERE m.conversation=t.id)
 FROM huetix_coss.conversations t JOIN huetix_m0.projects p ON p.id=t.project_id
 CROSS JOIN LATERAL (SELECT body,buyer FROM huetix_coss.messages m WHERE m.conversation=t.id ORDER BY m.id DESC LIMIT 1) last_message
 WHERE p.owner_username=$1 AND ($2='' OR p.id=$2)
 AND ($3='' OR (t.touched,t.id)<($4::timestamptz,$3)) ORDER BY t.touched DESC,t.id DESC LIMIT 100`, s.config.Username, c.Param("project_id"), cursor.BeforeID, cursor.BeforeTouched)
	if err != nil {
		unavailable(c)
		return
	}
	defer rows.Close()
	result := []gin.H{}
	for rows.Next() {
		var id, project, name, trade, last string
		var closed bool
		var touched, opened time.Time
		var waiting bool
		var unread int
		if rows.Scan(&id, &project, &name, &trade, &closed, &touched, &unread, &last, &waiting, &opened) != nil {
			unavailable(c)
			return
		}
		result = append(result, gin.H{"id": id, "project": project, "name": name, "trade": trade, "last": last, "unread": unread, "closed": closed, "touched": touched, "waiting": waiting, "opened": opened})
	}
	if rows.Err() != nil {
		unavailable(c)
		return
	}
	rows.Close()
	if s.workspaceAccess(c) {
		success(c, 200, result)
	}
}
func (s *Service) reply(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	var req chatInput
	if !decodeBounded(c, &req, 320000) || req.Device != "" || req.Action == "count" || !req.valid() {
		invalid(c)
		return
	}
	ctx := c.Request.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	var closed bool
	if tx.QueryRowContext(ctx, `SELECT t.closed FROM huetix_coss.conversations t JOIN huetix_m0.projects p ON p.id=t.project_id
 WHERE t.id=$1 AND p.owner_username=$2 AND ($3='' OR p.id=$3) FOR UPDATE OF t`, req.ID, s.config.Username, c.Param("project_id")).Scan(&closed) != nil {
		missing(c)
		return
	}
	if req.Action == "close" || req.Action == "open" {
		closed = req.Action == "close"
		if _, err = tx.ExecContext(ctx, `UPDATE huetix_coss.conversations SET closed=$2 WHERE id=$1`, req.ID, closed); err != nil {
			unavailable(c)
			return
		}
	}
	if req.Action == "send" && (closed || !addChat(ctx, tx, req.ID, false, req)) {
		invalid(c)
		return
	}
	history, err := chatHistory(ctx, tx, req.ID, false)
	if err != nil {
		unavailable(c)
		return
	}
	if s.commitSetupWrite(c, tx) {
		success(c, 200, gin.H{"messages": history, "closed": closed})
	}
}

// Count conversations, not messages. Loading the shell never marks a message seen.
func (s *Service) inboxCount(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	var count int64
	if err := s.db.QueryRowContext(c.Request.Context(), `SELECT count(*) FROM huetix_coss.conversations t
 JOIN huetix_m0.projects p ON p.id=t.project_id
 WHERE p.owner_username=$1 AND EXISTS(SELECT FROM huetix_coss.messages m WHERE m.conversation=t.id AND m.buyer AND NOT m.seen)`, s.config.Username).Scan(&count); err != nil {
		unavailable(c)
		return
	}
	if s.installationOwner(c) {
		success(c, 200, gin.H{"unread": count})
	}
}
