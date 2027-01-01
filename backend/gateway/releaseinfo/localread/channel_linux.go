//go:build linux

package localread

import (
	"context"
	"encoding/json"
	"syscall"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/releaseinfo"
)

// A single static object transports the four unchanged signed/hashed files.
// No URL, platform selection, issuer key or starting floor comes from it.
const MaxBundleBytes = 540 << 10
const channelFile = "channel.json"

type Bundle struct {
	Metadata  []byte `json:"metadata"`
	Signature []byte `json:"signature"`
	Manifest  []byte `json:"manifest"`
	Config    []byte `json:"config"`
}

func (b Bundle) validSize() bool {
	return len(b.Metadata) > 0 && len(b.Metadata) <= 4096 && len(b.Signature) == 64 &&
		len(b.Manifest) > 0 && len(b.Manifest) <= 128<<10 && len(b.Config) > 0 && len(b.Config) <= 256<<10
}

type channelRecord struct {
	SyncedAt int64  `json:"synced_at"`
	Bundle   Bundle `json:"bundle"`
}

// AcceptBundle runs in the independent operator process. Fetch before taking
// the lock. A missing/invalid response revokes the online offer, never the
// monotone floor. If interrupted between commits, the previous evidence
// cannot pass the newer floor. Retry from the named durable files.
func AcceptBundle(ctx context.Context, trusted, inbox, pin string, raw []byte) releaseinfo.Result {
	return acceptBundle(ctx, trusted, inbox, pin, raw, time.Now)
}

func acceptBundle(ctx context.Context, trusted, inbox, pin string, raw []byte, clock func() time.Time) releaseinfo.Result {
	refuse := releaseinfo.Result{State: releaseinfo.Unavailable}
	r, err := pinnedReader(trusted, inbox, pin)
	if err != nil {
		return refuse
	}
	var bundle Bundle
	valid := len(raw) > 0 && len(raw) <= MaxBundleBytes && canonical(raw, &bundle) && bundle.validSize()
	result := refuse
	ok := r.withFloor(ctx, syscall.LOCK_EX, true, func(floor releaseinfo.Checkpoint, d, b *directory) bool {
		now := clock()
		if !valid {
			return atomicStore(ctx, b, d, channelFile, []byte("{}"))
		}
		checked, next := releaseinfo.Check(r.policy, r.installed, floor, now, bundle.Metadata, bundle.Signature, bundle.Manifest, bundle.Config)
		if next == (releaseinfo.Checkpoint{}) {
			result = checked
			return atomicStore(ctx, b, d, channelFile, []byte("{}"))
		}
		if next != floor && (next.Sequence <= floor.Sequence || !replace(ctx, d, b, next)) {
			return false
		}
		if syscall.Fsync(d.fd) != nil {
			return false
		}
		saved, err := json.Marshal(channelRecord{SyncedAt: now.Unix(), Bundle: bundle})
		if err != nil || !atomicStore(ctx, b, d, channelFile, saved) {
			return false
		}
		again, confirmed := releaseinfo.Check(r.policy, r.installed, next, clock(), bundle.Metadata, bundle.Signature, bundle.Manifest, bundle.Config)
		if again != checked || confirmed != next {
			return false
		}
		result = checked
		return true
	})
	if !ok {
		return refuse
	}
	return result
}

// Offline removes only the online cache under the same exclusive lease.
// Stop all observers first. A missing or stale four-file input is never an
// offer. The profile, its lock and the live checkpoint stay untouched.
func Offline(ctx context.Context, trusted, inbox, pin string) bool {
	r, err := pinnedReader(trusted, inbox, pin)
	if err != nil {
		return false
	}
	return r.withFloor(ctx, syscall.LOCK_EX, true, func(_ releaseinfo.Checkpoint, d, b *directory) bool {
		if ctx.Err() != nil || !d.current() || !b.current() {
			return false
		}
		if err := syscall.Unlinkat(b.fd, channelFile); err != nil && err != syscall.ENOENT {
			return false
		}
		return syscall.Fsync(b.fd) == nil && b.refresh()
	})
}

// NextProfile prints no keys other than the already admitted public key.
// It cannot change the installed identity, allow a schema migration or
// authorize a restart. The host must still verify the new running image.
func NextProfile(ctx context.Context, trusted, inbox, pin, image string) ([]byte, bool) {
	r, err := pinnedReader(trusted, inbox, pin)
	if err != nil {
		return nil, false
	}
	v, ok := r.offer(ctx, time.Now)
	if !ok || v.Image != image {
		return nil, false
	}
	raw, err := marshalProfile(r.policy, releaseinfo.Installed{Version: v.Version, Schema: r.installed.Schema,
		Image: releaseinfo.Image{BuildID: v.Build, ManifestDigest: v.Image[len(r.policy.Repository)+1:], ConfigDigest: v.Config}})
	return raw, err == nil && ctx.Err() == nil && time.Now().Unix() < v.Expires
}
