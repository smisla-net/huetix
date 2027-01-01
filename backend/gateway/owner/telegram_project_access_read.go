package owner

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/telegrammanage"
	"github.com/smisla-net/huetix/backend/gateway/telegrammanage/grantstore"
)

const telegramProjectAccessReadPath = "/api/admin/projects/:project_id/telegram-access"

var errTelegramProjectAccessUnavailable = errors.New("telegram project access read unavailable")

// TelegramProjectAccessReadAdmission selects only the closed list projection
// for one runtime pool and exact owner origin, independently of notifications.
type TelegramProjectAccessReadAdmission struct {
	db          *sql.DB
	ownerOrigin string
	stock       func(context.Context, *sql.Tx) error
	writable    bool
}

// AdmitTelegramProjectAccessRead never provisions grants or sends Telegram.
// Explicit issuance disabled startup selection uses it for the optional owner route.
// Each authorized read transaction rechecks the stock and list-only catalogs.
func AdmitTelegramProjectAccessRead(ctx context.Context, db *sql.DB, ownerOrigin string,
	stock func(context.Context, *sql.Tx) error) (*TelegramProjectAccessReadAdmission, error) {
	return admitTelegramProjectAccess(ctx, db, ownerOrigin, stock, false)
}

func admitTelegramProjectAccess(ctx context.Context, db *sql.DB, ownerOrigin string,
	stock func(context.Context, *sql.Tx) error, writable bool) (*TelegramProjectAccessReadAdmission, error) {
	if _, ok := originHost(ownerOrigin); !ok || ctx == nil || db == nil || stock == nil {
		return nil, errTelegramProjectAccessUnavailable
	}
	bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tx, err := db.BeginTx(bounded, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, errTelegramProjectAccessUnavailable
	}
	defer tx.Rollback()
	qualify := grantstore.QualifyReadScopedV1
	if writable {
		qualify = grantstore.QualifyWriteProfileV1
	}
	if stock(bounded, tx) != nil || qualify(bounded, tx) != nil ||
		bounded.Err() != nil || tx.Commit() != nil {
		return nil, errTelegramProjectAccessUnavailable
	}
	return &TelegramProjectAccessReadAdmission{db: db, ownerOrigin: ownerOrigin, stock: stock, writable: writable}, nil
}

type telegramProjectAccessGrant struct {
	TelegramUserID string                  `json:"telegram_user_id"`
	Revision       string                  `json:"revision"`
	State          string                  `json:"state"`
	Permissions    []telegrammanage.Action `json:"permissions"`
}

type telegramProjectAccessView struct {
	ProjectID  string                       `json:"project_id"`
	Grants     []telegramProjectAccessGrant `json:"grants"`
	NextCursor int64                        `json:"-"`
	HasMore    bool                         `json:"has_more"`
}

func telegramProjectAccessViewOf(page grantstore.ScopedGrantPage) telegramProjectAccessView {
	view := telegramProjectAccessView{
		ProjectID: page.ProjectID,
		Grants:    make([]telegramProjectAccessGrant, 0, len(page.Items)),
		HasMore:   page.NextCursor != 0,
	}
	for _, grant := range page.Items {
		view.Grants = append(view.Grants, telegramProjectAccessGrantOf(grant))
	}
	view.NextCursor = page.NextCursor
	return view
}

func telegramProjectAccessGrantOf(grant grantstore.ScopedGrant) telegramProjectAccessGrant {
	item := telegramProjectAccessGrant{
		TelegramUserID: strconv.FormatInt(grant.TelegramUserID, 10),
		Revision:       strconv.FormatInt(grant.Revision, 10),
		State:          "granted",
		Permissions:    []telegrammanage.Action{},
	}
	mask := telegrammanage.PermissionMask(grant.PermissionMask)
	if mask == 0 {
		item.State = "revoked"
	}
	if mask&telegrammanage.PermitOrdersRead != 0 {
		item.Permissions = append(item.Permissions, telegrammanage.OrdersRead)
	}
	if mask&telegrammanage.PermitMetricsRead != 0 {
		item.Permissions = append(item.Permissions, telegrammanage.MetricsRead)
	}
	if mask&telegrammanage.PermitInvoiceCreate != 0 {
		item.Permissions = append(item.Permissions, telegrammanage.InvoiceCreate)
	}
	return item
}

// MountTelegramProjectAccessRead mounts one GET only, with no DB request at
// router construction. A nil, foreign or non-stock selection leaves it dark.
func (s *Service) MountTelegramProjectAccessRead(r gin.IRouter, read *TelegramProjectAccessReadAdmission) error {
	if read == nil || read.writable {
		return errTelegramProjectAccessUnavailable
	}
	return s.mountTelegramProjectAccessRead(r, read)
}

func (s *Service) mountTelegramProjectAccessRead(r gin.IRouter, read *TelegramProjectAccessReadAdmission) error {
	if s == nil || r == nil || read == nil || read.db == nil || read.db != s.db ||
		read.ownerOrigin != s.config.Origin || read.stock == nil || s.generation != nil {
		return errTelegramProjectAccessUnavailable
	}
	slot := make(chan struct{}, 1)
	handlers := []gin.HandlerFunc{noStore, s.RequireOwner}
	if !read.writable {
		handlers = append(handlers, noQuery)
	}
	handlers = append(handlers, func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		project, req := c.Param("project_id"), c.Request
		if !exactTelegramProjectAccessPath(project, req) {
			missing(c)
			return
		}
		if req.ContentLength != 0 || len(req.TransferEncoding) != 0 {
			invalid(c)
			return
		}
		after := int64(0)
		if read.writable {
			var ok bool
			after, ok = telegramProjectAccessCursor(req)
			if !ok {
				invalid(c)
				return
			}
		}
		select {
		case slot <- struct{}{}:
			defer func() { <-slot }()
		default:
			respondTelegramProjectAccess(c, telegramProjectAccessView{}, errTelegramProjectAccessUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(req.Context(), 3*time.Second)
		defer cancel()
		req = req.WithContext(ctx)
		view, err := s.readTelegramProjectAccess(ctx, req, project, read, after)
		if err == nil {
			err = s.AuthorizeOwner(req, project)
			// If ownership I/O blocked, repeat session/CSRF admission after it
			// as well. This read check is not a durable grant-write fence.
			if _, live := s.session(req, true); !live {
				err = ErrUnauthorized
			}
		}
		if err == nil && ctx.Err() != nil {
			err = errTelegramProjectAccessUnavailable
		}
		if read.writable && err == nil {
			success(c, http.StatusOK, writableTelegramProjectAccessViewOf(view))
			return
		}
		respondTelegramProjectAccess(c, view, err)
	})
	r.GET(telegramProjectAccessReadPath, handlers...)
	return nil
}

func (s *Service) readTelegramProjectAccess(ctx context.Context, req *http.Request, project string,
	read *TelegramProjectAccessReadAdmission, after int64) (telegramProjectAccessView, error) {
	var zero telegramProjectAccessView
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return zero, errTelegramProjectAccessUnavailable
	}
	defer tx.Rollback()
	if err := s.authorizeProject(ctx, tx, req, project); err != nil {
		return zero, err
	}
	session, live := s.session(req, true)
	if !live {
		return zero, ErrUnauthorized
	}
	if read.stock(ctx, tx) != nil {
		return zero, errTelegramProjectAccessUnavailable
	}
	readPage := grantstore.ReadScopedV1
	if read.writable {
		readPage = grantstore.ReadInWriteProfileV1
	}
	page, err := readPage(ctx, tx, project, session.Admin, after)
	if errors.Is(err, grantstore.ErrReadNotFound) {
		return zero, ErrNotFound
	}
	if err != nil || page.ProjectID != project || ctx.Err() != nil || tx.Commit() != nil {
		return zero, errTelegramProjectAccessUnavailable
	}
	return telegramProjectAccessViewOf(page), nil
}

func respondTelegramProjectAccess(c *gin.Context, view telegramProjectAccessView, err error) {
	switch {
	case errors.Is(err, ErrUnauthorized):
		failure(c, http.StatusForbidden, "auth.session_expired")
	case errors.Is(err, ErrNotFound):
		missing(c)
	case err != nil:
		failure(c, http.StatusServiceUnavailable, "telegram_project_access_unavailable")
	default:
		success(c, http.StatusOK, view)
	}
}
