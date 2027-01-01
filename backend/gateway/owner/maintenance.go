package owner

import (
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/maintenance"
	"github.com/smisla-net/huetix/backend/runtimecfg"
)

// The gateway never holds PostgreSQL backup privileges, a registry login or
// a deployment token. It can only enqueue these fixed owner operations.
func (s *Service) mountMaintenance(g *gin.RouterGroup, store maintenance.Store, selected *UpdateStatusSelection, build string, clock func() time.Time) {
	handle := func(c *gin.Context) {
		if !s.installationOwner(c) {
			return
		}
		var req struct {
			Action   string `json:"action"`
			Backup   string `json:"backup"`
			Schedule string `json:"schedule"`
			Version  string `json:"version"`
			Image    string `json:"image"`
			At       int64  `json:"at"`
			Verified bool   `json:"verified"`
		}
		write := c.Request.Method == http.MethodPost
		if write && !decodeBounded(c, &req, 2048) {
			invalid(c)
			return
		}
		var view maintenance.View
		var target maintenance.Target
		if write && (req.Action == "schedule" || req.Action == "install") {
			if selected == nil || !req.Verified || (req.Action == "install" && req.At != 0) {
				invalid(c)
				return
			}
			status := updateStatusFor(c.Request.Context(), build, clock, *selected).withinSignedLifetime(clock)
			r := status.Release
			if status.State != "available" || r == nil || r.InstalledSchema != r.TargetSchema || r.Image == "" || r.Image != req.Image || status.CandidateVersion != req.Version {
				failure(c, http.StatusConflict, "maintenance.release_changed")
				return
			}
			target = maintenance.Target{Version: req.Version, Image: r.Image, Build: status.targetBuild, Expires: r.ExpiresAt}
		}
		err := store.Lock(func() error {
			now := clock().Unix()
			var err error
			view, err = store.View(now)
			if err != nil || !write {
				return err
			}
			if !s.installationOwner(c) {
				return maintenance.ErrConflict
			}
			switch req.Action {
			case "backup":
				err = store.StartBackup(view, req.Backup, build)
			case "reconcile":
				if !req.Verified {
					return maintenance.ErrConflict
				}
				err = store.Reconcile(view, req.Schedule)
			case "cancel":
				err = store.Cancel(view, req.Schedule)
			case "schedule", "install":
				if req.Action == "install" {
					// Let the existing runner claim this on its next poll. Never silently
					// replace an operator's existing maintenance window.
					if view.Schedule != nil && view.Schedule.State == "scheduled" {
						return maintenance.ErrConflict
					}
					req.At = now + 1
				}
				err = store.Plan(view, req.Schedule, req.Backup, build, target, now, req.At)
			default:
				return maintenance.ErrConflict
			}
			if err != nil {
				return err
			}
			view, err = store.View(now)
			return err
		})
		if c.Writer.Written() {
			return
		}
		if errors.Is(err, maintenance.ErrConflict) {
			failure(c, http.StatusConflict, "maintenance.changed")
			return
		}
		if err != nil {
			unavailable(c)
			return
		}
		if s.installationOwner(c) {
			success(c, http.StatusOK, view)
		}
	}
	g.GET("/maintenance", handle)
	g.POST("/maintenance", handle)
}

func (s *Service) MountWorkspaceMaintenance(r *gin.Engine, selected *UpdateStatusSelection) {
	if s.config.Sources == nil {
		return
	}
	g := r.Group("/api/admin/workspace", noStore, s.RequireOwner, noQuery)
	s.mountMaintenance(g, maintenance.Store{Dir: maintenance.Directory}, selected, runtimecfg.BuildID(), time.Now)
}
