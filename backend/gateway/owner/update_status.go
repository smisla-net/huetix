package owner

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/releaseinfo"
	"github.com/smisla-net/huetix/backend/runtimecfg"
)

const (
	OwnerUpdateStatusPath = "/api/admin/update-status"
	updateStatusWait      = 150 * time.Millisecond
	updateStatusPending   = "verified_pending_record"
	updateFeedOff         = "not_configured"
	updateStatusV3Accept  = "application/json;profile=huetix-installation-release-status-v3"
	updateStatusV2Accept  = "application/json;profile=huetix-installation-release-status-v2"
)

var updateStatusSHA = regexp.MustCompile("^[0-9a-f]{40}$")

// UpdateStatusEvidence comes exclusively from an operator-admitted local
// readback, never HTTP input or a registry response directly. Floor is the
// independently stored durable checkpoint, not part of the candidate bundle.
type UpdateStatusEvidence struct {
	Floor     releaseinfo.Checkpoint
	SyncedAt  int64
	Metadata  []byte
	Signature []byte
	Manifest  []byte
	Config    []byte
}

// UpdateStatusReadback synchronously calls verify at most once under the
// same held, read-only operator lease for the latest trusted floor and batch.
// It returns true only after verifying the readback is still current under
// that lease, including the selected installed identity and schema. The input
// byte slices cannot be reused or mutated while verify
// is running. It must respect cancellation, do no external fetch or write,
// and never initialize or advance the floor. Stock leaves it nil unless commissioned.
type UpdateStatusReadback func(ctx context.Context, verify func(UpdateStatusEvidence)) bool

// UpdateStatusSelection is admitted by trusted self-host composition.
// Installed image/schema identity must already have been independently
// checked by the operator, and Policy must not be obtained from the inbox.
type UpdateStatusSelection struct {
	Policy    releaseinfo.Policy
	Installed releaseinfo.Installed
	Readback  UpdateStatusReadback
}

// Only the v3 projection can include these bounded, authenticated fields.
type releaseDetails struct {
	PublishedAt     int64                `json:"published_at"`
	ExpiresAt       int64                `json:"expires_at"`
	SyncedAt        int64                `json:"synced_at,omitempty"`
	InstalledSchema uint32               `json:"installed_schema"`
	TargetSchema    uint32               `json:"target_schema"`
	Image           string               `json:"image,omitempty"`
	History         []releaseinfo.Change `json:"history,omitempty"`
}

type updateStatusData struct {
	Release          *releaseDetails `json:"release,omitempty"`
	BuildSHA         string          `json:"build_sha,omitempty"`
	State            string          `json:"update_state"`
	InstalledVersion string          `json:"installed_version,omitempty"`
	CandidateVersion string          `json:"candidate_version,omitempty"`

	targetBuild     string    // Private, signed target for a same-schema schedule.
	noticeExpiresAt time.Time // Internal only; bound by the verified local notice.
}

type updateReadScope struct{ context.Context }

func (updateReadScope) Value(any) any { return nil }

func updateBuildIdentity(build string) updateStatusData {
	out := updateStatusData{State: string(releaseinfo.Unavailable)}
	if updateStatusSHA.MatchString(build) && build != "0000000000000000000000000000000000000000" {
		out.BuildSHA = build
	}
	return out
}

// withinSignedLifetime drops a release verdict without discarding the
// independently verified installed profile. The caller uses its trusted clock.
func (out updateStatusData) withinSignedLifetime(clock func() time.Time) updateStatusData {
	if !out.noticeExpiresAt.IsZero() && !clock().Before(out.noticeExpiresAt) {
		out.State = string(releaseinfo.Stale)
		out.CandidateVersion = ""
		out.Release = nil
		out.noticeExpiresAt = time.Time{}
	}
	return out
}

func updateStatusFor(ctx context.Context, build string, clock func() time.Time, selected UpdateStatusSelection) updateStatusData {
	out := updateBuildIdentity(build)
	if out.BuildSHA == "" || ctx == nil || ctx.Err() != nil || clock == nil || selected.Readback == nil ||
		selected.Installed.Image.BuildID != build {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, updateStatusWait)
	defer cancel()

	checked, calls := out, 0
	ok := selected.Readback(updateReadScope{ctx}, func(e UpdateStatusEvidence) {
		calls++
		if calls != 1 || ctx.Err() != nil {
			return
		}
		r, next := releaseinfo.Check(selected.Policy, selected.Installed, e.Floor, clock(),
			e.Metadata, e.Signature, e.Manifest, e.Config)
		checked.InstalledVersion = r.InstalledVersion
		switch r.State {
		case releaseinfo.Unavailable, releaseinfo.Unverified, releaseinfo.Stale, releaseinfo.Downgrade, releaseinfo.ArtifactMismatch:
			checked.State = string(r.State)
		case releaseinfo.Current, releaseinfo.Available, releaseinfo.Incompatible:
			if next == (releaseinfo.Checkpoint{}) {
				break
			}
			// Read only the expiry of the already authenticated canonical
			// bytes, while still in the operator's immutable readback lease.
			var m releaseinfo.Metadata
			if json.Unmarshal(e.Metadata, &m) != nil || m.ExpiresAt <= 0 {
				break
			}
			checked.noticeExpiresAt = time.Unix(m.ExpiresAt, 0)
			if next != e.Floor {
				checked.State = updateStatusPending
				break
			}
			checked.State = string(r.State)
			d := &releaseDetails{PublishedAt: m.PublishedAt, ExpiresAt: m.ExpiresAt, SyncedAt: e.SyncedAt,
				InstalledSchema: selected.Installed.Schema, TargetSchema: m.Release.TargetSchema, History: m.History}
			if r.State == releaseinfo.Available && selected.Installed.Schema == m.Release.TargetSchema {
				checked.targetBuild = m.Release.Image.BuildID
				d.Image = selected.Policy.Repository + "@" + m.Release.Image.ManifestDigest
			}
			checked.Release = d
			if r.State != releaseinfo.Current {
				checked.CandidateVersion = r.CandidateVersion
			}
		}
	})
	if !ok || calls != 1 || ctx.Err() != nil {
		return out
	}
	return checked.withinSignedLifetime(clock)
}

// MountUpdateStatus explicitly adds a read-only owner route. Stock startup
// defaults to build identity only. No request can supply
// the policy, installed profile, local paths, clock or release bytes.
func (s *Service) MountUpdateStatus(router *gin.Engine, selected *UpdateStatusSelection) {
	if s == nil || router == nil {
		return
	}
	s.mountUpdateStatus(router, selected, runtimecfg.BuildID(), time.Now)
}

func (s *Service) mountUpdateStatus(router *gin.Engine, selected *UpdateStatusSelection, localBuild string, clock func() time.Time) {
	var selection UpdateStatusSelection
	configured := selected != nil
	if configured {
		selection = *selected
	}
	// Reserve only one optional local verification at a time. Excess requests
	// still get build identity but never queue behind readback work.
	slot := make(chan struct{}, 1)
	router.GET(OwnerUpdateStatusPath, noStore, s.RequireOwner, noQuery, func(c *gin.Context) {
		req := c.Request
		if req.URL.EscapedPath() != OwnerUpdateStatusPath || req.ContentLength != 0 || len(req.TransferEncoding) != 0 {
			invalid(c)
			return
		}
		ctx := req.Context()
		c.Writer.Header().Add("Vary", "Accept")
		fields := req.Header.Values("Accept")
		v3 := len(fields) == 1 && fields[0] == updateStatusV3Accept
		out := updateBuildIdentity(localBuild)
		if !configured {
			if v3 || len(fields) == 1 && fields[0] == updateStatusV2Accept {
				out.State = updateFeedOff
			}
		} else {
			select {
			case slot <- struct{}{}:
				out = func() updateStatusData {
					defer func() { <-slot }()
					return updateStatusFor(ctx, localBuild, clock, selection)
				}()
			default:
				// Busy verification is unavailable, never "not configured".
			}
		}
		if _, fresh := s.session(c.Request, true); !fresh {
			failure(c, http.StatusForbidden, "auth.session_expired")
			return
		}
		if ctx.Err() != nil {
			return
		}
		// An otherwise valid notice may expire after readback, including while
		// the fresh owner check completes. Fence the response itself.
		if !v3 {
			out.Release = nil
		}
		success(c, http.StatusOK, out.withinSignedLifetime(clock))
	})
}
