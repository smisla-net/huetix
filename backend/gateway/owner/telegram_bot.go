package owner

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/telegrambot"
)

// MountTelegramBot is installation scoped, never a project recipient API.
// It shares the stock owner origin, session and anti-CSRF guards.
func (s *Service) MountTelegramBot(r gin.IRouter, bot *telegrambot.Runtime) {
	if s == nil || s.generation != nil || !bot.Matches(s.db, s.config.Username, s.config.Origin) {
		return
	}
	const path = "/api/admin/telegram-bot"
	handler := func(c *gin.Context) {
		req := c.Request
		c.Header("X-Content-Type-Options", "nosniff")
		if req.URL.EscapedPath() != c.FullPath() {
			invalid(c)
			return
		}
		ctx, cancel := context.WithTimeout(req.Context(), 21*time.Second)
		defer cancel()
		valid := func() bool { _, ok := s.session(req, true); return ok && ctx.Err() == nil }
		var out any
		var err error
		if req.Method == http.MethodGet {
			if req.ContentLength != 0 || len(req.TransferEncoding) != 0 {
				invalid(c)
				return
			}
			out, err = bot.Status(ctx)
		} else {
			var in telegrambot.Request
			if !decode(c, &in) || in.Mode == "" || in.Revision == "" || !s.checkSetupSession(c) {
				if !c.Writer.Written() {
					invalid(c)
				}
				return
			}
			if req.Method == http.MethodPost {
				out, err = bot.Preview(ctx, in)
			} else {
				out, err = bot.Apply(ctx, in, valid)
			}
		}
		switch {
		case !valid() || errors.Is(err, telegrambot.ErrUnauthorized):
			failure(c, 403, "auth.session_expired")
		case err == nil:
			success(c, 200, out)
		case errors.Is(err, telegrambot.ErrConflict), errors.Is(err, telegrambot.ErrForeign):
			failure(c, 409, telegrambot.UserError(err))
		case telegrambot.UserError(err) == "invalid_bot":
			failure(c, 400, "invalid_bot")
		default:
			failure(c, 503, "bot_unavailable")
		}
	}
	r.GET(path, noStore, s.RequireOwner, noQuery, handler)
	r.POST(path+"/preview", noStore, s.RequireOwner, noQuery, handler)
	r.PUT(path, noStore, s.RequireOwner, noQuery, handler)
}
