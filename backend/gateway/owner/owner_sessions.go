package owner

import (
	"net/http"
	"net/netip"
	"strings"

	"github.com/gin-gonic/gin"
)

func (s *Service) observeOwner(r *http.Request) {
	ua := r.UserAgent()
	if len(ua) > 512 {
		ua = ua[:512]
	}
	os, browser, mobile := "—", "—", false
	switch {
	case strings.Contains(ua, "Android"):
		os, mobile = "Android", true
	case strings.Contains(ua, "iPhone"), strings.Contains(ua, "iPad"):
		os, mobile = "iOS", true
	case strings.Contains(ua, "Windows"):
		os = "Windows"
	case strings.Contains(ua, "Macintosh"):
		os = "macOS"
	case strings.Contains(ua, "Linux"):
		os = "Linux"
	}
	switch {
	case strings.Contains(ua, "Edg/"):
		browser = "Edge"
	case strings.Contains(ua, "Firefox/"), strings.Contains(ua, "FxiOS/"):
		browser = "Firefox"
	case strings.Contains(ua, "Brave/"):
		browser = "Brave"
	case strings.Contains(ua, "Chrome/"), strings.Contains(ua, "CriOS/"):
		browser = "Chrome"
	case strings.Contains(ua, "Safari/"):
		browser = "Safari"
	}
	// RemoteAddr is the trusted transport connection. Behind a reverse proxy
	// this is its address; do not trust user-provided forwarding headers.
	peer, _ := netip.ParseAddrPort(r.RemoteAddr)
	s.sessions.ObserveOwner(sessionToken(r), os+" · "+browser, peer.Addr().Unmap(), mobile)
}

// Both routes are mounted on the no-store, no-query RequireOwner group.
// A POST names only previously displayed peers. Racing logins stay intact.
func (s *Service) ownerSessions(c *gin.Context) {
	var request struct {
		End []string `json:"end"`
	}
	if c.Request.Method == http.MethodPost && (!decodeBounded(c, &request, 4608) || len(request.End) == 0) {
		invalid(c)
		return
	}
	rows, ok := s.sessions.OwnerSessions(sessionToken(c.Request), request.End)
	if !ok {
		failure(c, http.StatusConflict, "auth.sessions_changed")
		return
	}
	success(c, http.StatusOK, gin.H{"sessions": rows})
}
