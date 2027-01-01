package owner

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/telegrammanage"
	"github.com/smisla-net/huetix/backend/gateway/telegrammanage/grantstore"
)

// TelegramProjectAccessWriteAdmission binds the separate owner grant editor
// to an admitted stock runtime pool and exact origin.
type TelegramProjectAccessWriteAdmission struct {
	read *TelegramProjectAccessReadAdmission
}

func AdmitTelegramProjectAccessWrite(ctx context.Context, db *sql.DB, ownerOrigin string,
	stock func(context.Context, *sql.Tx) error) (*TelegramProjectAccessWriteAdmission, error) {
	read, err := admitTelegramProjectAccess(ctx, db, ownerOrigin, stock, true)
	if err != nil {
		return nil, err
	}
	return &TelegramProjectAccessWriteAdmission{read: read}, nil
}

type writableTelegramProjectAccessView struct {
	telegramProjectAccessView
	WriteEnabled bool    `json:"write_enabled"`
	Next         *string `json:"next_cursor"`
}

func writableTelegramProjectAccessViewOf(view telegramProjectAccessView) writableTelegramProjectAccessView {
	result := writableTelegramProjectAccessView{telegramProjectAccessView: view, WriteEnabled: true}
	if view.NextCursor != 0 {
		cursor := strconv.FormatInt(view.NextCursor, 10)
		result.Next = &cursor
	}
	return result
}

func exactTelegramProjectAccessPath(project string, req *http.Request) bool {
	return projectPattern.MatchString(project) && req.URL.EscapedPath() == "/api/admin/projects/"+project+"/telegram-access"
}

func telegramProjectAccessCursor(req *http.Request) (int64, bool) {
	raw := req.URL.RawQuery
	if raw == "" && !req.URL.ForceQuery {
		return 0, true
	}
	value, ok := strings.CutPrefix(raw, "after=")
	if !ok {
		return 0, false
	}
	cursor, valid := canonicalTelegramGrantDecimal(value)
	return cursor, valid && cursor < 1<<52
}

type telegramProjectAccessWriteInput struct {
	UserID      string                  `json:"telegram_user_id"`
	Expected    string                  `json:"expected_revision"`
	Permissions []telegrammanage.Action `json:"permissions"`
}

func canonicalTelegramGrantDecimal(value string) (int64, bool) {
	number, err := strconv.ParseInt(value, 10, 64)
	return number, err == nil && number >= 0 && strconv.FormatInt(number, 10) == value
}

func (in telegramProjectAccessWriteInput) fields() (user, expected int64, mask int16, ok bool) {
	user, userOK := canonicalTelegramGrantDecimal(in.UserID)
	expected, revisionOK := canonicalTelegramGrantDecimal(in.Expected)
	if !userOK || user == 0 || user >= 1<<52 || !revisionOK || in.Permissions == nil || len(in.Permissions) > 3 {
		return 0, 0, 0, false
	}
	var permissions telegrammanage.PermissionMask
	for _, permission := range in.Permissions {
		var bit telegrammanage.PermissionMask
		switch permission {
		case telegrammanage.OrdersRead:
			bit = telegrammanage.PermitOrdersRead
		case telegrammanage.MetricsRead:
			bit = telegrammanage.PermitMetricsRead
		case telegrammanage.InvoiceCreate:
			bit = telegrammanage.PermitInvoiceCreate
		default:
			return 0, 0, 0, false
		}
		if permissions&bit != 0 {
			return 0, 0, 0, false
		}
		permissions |= bit
	}
	return user, expected, int16(permissions), true
}

// MountTelegramProjectAccessWrite mounts the writable list and its exact
// PUT mutation after startup has admitted the explicit write profile.
func (s *Service) MountTelegramProjectAccessWrite(r gin.IRouter, write *TelegramProjectAccessWriteAdmission) error {
	if write == nil || write.read == nil || !write.read.writable {
		return errTelegramProjectAccessUnavailable
	}
	if err := s.mountTelegramProjectAccessRead(r, write.read); err != nil {
		return err
	}
	slot := make(chan struct{}, 1)
	r.PUT(telegramProjectAccessReadPath, noStore, s.RequireOwner, noQuery, func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		project := c.Param("project_id")
		if !exactTelegramProjectAccessPath(project, c.Request) {
			missing(c)
			return
		}
		var input telegramProjectAccessWriteInput
		if !decode(c, &input) {
			invalid(c)
			return
		}
		user, expected, mask, valid := input.fields()
		if !valid {
			invalid(c)
			return
		}
		select {
		case slot <- struct{}{}:
			defer func() { <-slot }()
		default:
			respondTelegramProjectAccess(c, telegramProjectAccessView{}, errTelegramProjectAccessUnavailable)
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
		defer cancel()
		c.Request = c.Request.WithContext(ctx)
		tx, ok := s.beginProjectWrite(c)
		if !ok {
			return
		}
		defer tx.Rollback()
		session, live := s.session(c.Request, true)
		if !live {
			respondTelegramProjectAccess(c, telegramProjectAccessView{}, ErrUnauthorized)
			return
		}
		if write.read.stock(ctx, tx) != nil {
			respondTelegramProjectAccess(c, telegramProjectAccessView{}, errTelegramProjectAccessUnavailable)
			return
		}
		grant, changed, err := grantstore.SetScopedV1(ctx, tx, project, session.Admin, user, expected, mask)
		if err != nil {
			if !s.checkSetupSession(c) {
				return
			}
			switch {
			case errors.Is(err, grantstore.ErrReadNotFound):
				missing(c)
			case errors.Is(err, grantstore.ErrWriteConflict):
				failure(c, http.StatusConflict, "telegram_project_access_conflict")
			default:
				respondTelegramProjectAccess(c, telegramProjectAccessView{}, errTelegramProjectAccessUnavailable)
			}
			return
		}
		if s.commitSetupWrite(c, tx) {
			success(c, http.StatusOK, gin.H{
				"project_id": project, "grant": telegramProjectAccessGrantOf(grant), "changed": changed,
			})
		}
	})
	return nil
}
