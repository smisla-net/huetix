//go:build linux

package owner

import (
	"context"

	"github.com/smisla-net/huetix/backend/gateway/releaseinfo"
	"github.com/smisla-net/huetix/backend/gateway/releaseinfo/localread"
)

// LocalUpdateStatusSelection binds the optional owner view to the existing
// admitted local read-only protocol. Callers must independently attest the
// installed image/schema and commission the protected profile/floor. Nothing
// here mounts a route, opens an updater, or writes a file.
func LocalUpdateStatusSelection(profileDir, inboxDir string, policy releaseinfo.Policy, installed releaseinfo.Installed) (*UpdateStatusSelection, error) {
	r, err := localread.New(profileDir, inboxDir, policy, installed)
	if err != nil {
		return nil, err
	}
	return adaptUpdateReader(r, policy, installed), nil
}

// CommissionedUpdateStatus is an optional operator selection. An unusable
// configuration remains unavailable, without blocking normal startup.
func CommissionedUpdateStatus(identity, build string, schema uint32) *UpdateStatusSelection {
	if identity == "" {
		return nil
	}
	r, policy, installed, err := localread.Mounted("/run/huetix-release/trusted", "/run/huetix-release/inbox", identity, build, schema)
	if err != nil {
		return &UpdateStatusSelection{}
	}
	return adaptUpdateReader(r, policy, installed)
}

func adaptUpdateReader(r *localread.Reader, policy releaseinfo.Policy, installed releaseinfo.Installed) *UpdateStatusSelection {
	return &UpdateStatusSelection{Policy: policy, Installed: installed,
		Readback: func(ctx context.Context, verify func(UpdateStatusEvidence)) bool {
			if verify == nil {
				return false
			}
			return r.Read(ctx, func(e localread.Evidence) {
				verify(UpdateStatusEvidence{Floor: e.Floor, SyncedAt: e.SyncedAt, Metadata: e.Metadata, Signature: e.Signature,
					Manifest: e.Manifest, Config: e.Config})
			})
		},
	}
}
