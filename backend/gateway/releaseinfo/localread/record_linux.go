//go:build linux

package localread

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"syscall"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/releaseinfo"
)

// Record checks a staged offline notice against an independently pinned
// profile. Only the local operator invokes it, never a request handler.
// A failed sync or lost lease can mean an uncertain commit. Always reread
// from disk on retry, never recreate a missing or older checkpoint.
func Record(ctx context.Context, trusted, inbox, profileSHA string) releaseinfo.Result {
	return record(ctx, trusted, inbox, profileSHA, time.Now)
}

func pinnedReader(trusted, inbox, pin string) (*Reader, error) {
	dir, err := openPrivateDir(trusted)
	if err != nil {
		return nil, errRefuse
	}
	raw, err := dir.read("profile.json", 4096)
	dir.close()
	sum := sha256.Sum256(raw)
	var p profile
	if err != nil || hex.EncodeToString(sum[:]) != pin || !canonical(raw, &p) || p.Format != profileFormat {
		return nil, errRefuse
	}
	policy := releaseinfo.Policy{Repository: p.Repository}
	if !lowerHex(p.PublicKey, policy.TrustedKey[:]) {
		return nil, errRefuse
	}
	installed := releaseinfo.Installed{Version: p.InstalledVersion, Image: p.InstalledImage, Schema: p.InstalledSchema}
	return New(trusted, inbox, policy, installed)
}

// Offer identifies a signed, durable same-schema release. It grants no
// permission to deploy. Recheck the exact offer at execution time.
type Offer struct {
	Version string `json:"version"`
	Build   string `json:"build"`
	Image   string `json:"image"`
	Config  string `json:"config_digest"`
	Subject string `json:"subject"`
	Expires int64  `json:"expires_at"`
}

// ReadOffer is a read-only consumer. Never turn a pending record into an
// actionable offer and never offer an unattended schema migration.
func ReadOffer(ctx context.Context, trusted, inbox, pin string) (Offer, bool) {
	r, err := pinnedReader(trusted, inbox, pin)
	if err != nil {
		return Offer{}, false
	}
	return r.offer(ctx, time.Now)
}

func (r *Reader) offer(ctx context.Context, clock func() time.Time) (Offer, bool) {
	var offer Offer
	ok := r.Read(ctx, func(e Evidence) {
		result, next := releaseinfo.Check(r.policy, r.installed, e.Floor, clock(), e.Metadata, e.Signature, e.Manifest, e.Config)
		if result.State != releaseinfo.Available || next != e.Floor || next.Release.TargetSchema != r.installed.Schema {
			return
		}
		var m releaseinfo.Metadata
		if json.Unmarshal(e.Metadata, &m) != nil {
			return
		}
		v := next.Release
		offer = Offer{Version: v.Version, Build: v.Image.BuildID, Image: r.policy.Repository + "@" + v.Image.ManifestDigest, Config: v.Image.ConfigDigest, Subject: hex.EncodeToString(next.SubjectSHA[:]), Expires: m.ExpiresAt}
	})
	if !ok || offer.Version == "" || offer.Expires <= clock().Unix() {
		return Offer{}, false
	}
	return offer, true
}

func record(ctx context.Context, trusted, inbox, pin string, clock func() time.Time) releaseinfo.Result {
	refuse := releaseinfo.Result{State: releaseinfo.Unavailable}
	reader, err := pinnedReader(trusted, inbox, pin)
	if err != nil {
		return refuse
	}
	policy, installed := reader.policy, reader.installed
	var result releaseinfo.Result
	ok := reader.snapshot(ctx, syscall.LOCK_EX, func(e Evidence, d, b *directory) bool {
		verified, next := releaseinfo.Check(policy, installed, e.Floor, clock(), e.Metadata, e.Signature, e.Manifest, e.Config)
		result = verified
		if next == (releaseinfo.Checkpoint{}) {
			return true
		}
		if next != e.Floor {
			if next.Sequence <= e.Floor.Sequence || !replace(ctx, d, b, next) {
				return false
			}
		}
		// Also sync on an exact retry after a possibly interrupted rename.
		if syscall.Fsync(d.fd) != nil {
			return false
		}
		again, floor := releaseinfo.Check(policy, installed, next, clock(), e.Metadata, e.Signature, e.Manifest, e.Config)
		return again == verified && floor == next
	})
	if !ok {
		return refuse
	}
	return result
}

// Refresh only the directory generation changed by our create or rename.
// The original lock, profile and all other pinned leaves must stay current.
func (d *directory) refresh() bool {
	var s syscall.Stat_t
	if syscall.Fstat(d.fd, &s) != nil || !sameObject(s, d.id) || s.Mode != d.id.Mode || s.Uid != d.id.Uid || s.Gid != d.id.Gid {
		return false
	}
	d.id = s
	return d.current()
}

func replace(ctx context.Context, d, b *directory, next releaseinfo.Checkpoint) bool {
	raw, err := marshalCheckpoint(next)
	return err == nil && atomicStore(ctx, d, b, "checkpoint.json", raw)
}

// Atomic durable publication under the caller's existing exclusive lease.
// Keep the original directory and all unrelated leaves pinned through rename.
func atomicStore(ctx context.Context, d, b *directory, target string, raw []byte) bool {
	if !d.current() || !b.current() {
		return false
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return false
	}
	name := ".floor-" + hex.EncodeToString(nonce[:])
	fd, err := syscall.Openat(d.fd, name, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return false
	}
	defer syscall.Unlinkat(d.fd, name)
	n, writeErr := syscall.Write(fd, raw)
	syncErr := syscall.Fsync(fd)
	closeErr := syscall.Close(fd)
	if n != len(raw) || writeErr != nil || syncErr != nil || closeErr != nil {
		return false
	}
	staged, err := d.read(name, len(raw))
	if err != nil || !bytes.Equal(staged, raw) || !d.refresh() || !b.current() || ctx.Err() != nil {
		return false
	}
	if syscall.Renameat(d.fd, name, d.fd, target) != nil {
		return false
	}
	if syscall.Fsync(d.fd) != nil {
		return false
	}
	// Reopen the committed name and verify its bytes before exposing a result.
	keep := d.leaves[:0]
	for _, x := range d.leaves {
		if x.name == name || x.name == target {
			_ = syscall.Close(x.fd)
		} else {
			keep = append(keep, x)
		}
	}
	d.leaves = keep
	got, err := d.read(target, len(raw))
	return err == nil && bytes.Equal(got, raw) && d.refresh()
}

// PublisherFiles serializes the independently verified, initial identity
// for the offline release packager. It never writes or resets a live floor.
func PublisherFiles(p releaseinfo.Policy, installed releaseinfo.Installed, floor releaseinfo.Checkpoint) ([]byte, []byte, error) {
	scope, ok := p.ScopeID()
	if !ok || scope != floor.Scope || installed.Version != floor.Release.Version || installed.Image != floor.Release.Image || installed.Schema != floor.Release.TargetSchema {
		return nil, nil, errRefuse
	}
	identity, err := marshalProfile(p, installed)
	if err != nil {
		return nil, nil, err
	}
	body, err := marshalCheckpoint(floor)
	return identity, body, err
}

func marshalCheckpoint(next releaseinfo.Checkpoint) ([]byte, error) {
	return json.Marshal(checkpoint{Format: checkpointFormat, Scope: hex.EncodeToString(next.Scope[:]), Subject: hex.EncodeToString(next.SubjectSHA[:]), Sequence: next.Sequence, PublishedAt: next.PublishedAt, Release: next.Release})
}

func marshalProfile(p releaseinfo.Policy, installed releaseinfo.Installed) ([]byte, error) {
	return json.Marshal(profile{Format: profileFormat, Repository: p.Repository, PublicKey: hex.EncodeToString(p.TrustedKey[:]), InstalledVersion: installed.Version, InstalledImage: installed.Image, InstalledSchema: installed.Schema})
}
