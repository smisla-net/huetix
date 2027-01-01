package owner

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/publicreleases"
)

const ownerPublicReleasesPath = "/api/admin/public-releases"

func (s *Service) MountPublicReleases(router *gin.Engine, feed *publicreleases.Feed) {
	mount := func(method, path string) {
		router.Handle(method, path, noStore, s.RequireOwner, noQuery, func(c *gin.Context) {
			req := c.Request
			if req.URL.EscapedPath() != path || req.URL.ForceQuery || req.ContentLength != 0 || len(req.TransferEncoding) != 0 {
				invalid(c)
				return
			}
			ctx := req.Context()
			out := feed.Cached()
			if method == http.MethodPost {
				out = feed.Refresh(ctx)
			}
			if _, fresh := s.session(req, true); !fresh {
				failure(c, http.StatusForbidden, "auth.session_expired")
				return
			}
			if ctx.Err() == nil {
				success(c, http.StatusOK, out)
			}
		})
	}
	mount(http.MethodGet, ownerPublicReleasesPath)
	mount(http.MethodPost, ownerPublicReleasesPath+"/refresh")
}
