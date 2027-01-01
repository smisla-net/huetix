//go:build linux

// Package localread reads an admitted self-host release profile, its durable
// floor and a separately staged signed inbox. Reader is read-only. The separate operator
// command can record verified notices. Neither fetches remote data.
package localread

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/releaseinfo"
	"golang.org/x/sys/unix"
)

const (
	profileFormat    = "huetix.release-check.profile.v1"
	checkpointFormat = "huetix.release-check.checkpoint.v1"
)

var errRefuse = errors.New("release readback unavailable")

type profile struct {
	Format           string            `json:"format"`
	Repository       string            `json:"repository"`
	PublicKey        string            `json:"public_key_hex"`
	InstalledVersion string            `json:"installed_version"`
	InstalledImage   releaseinfo.Image `json:"installed_image"`
	InstalledSchema  uint32            `json:"installed_schema"`
}

type checkpoint struct {
	Format      string              `json:"format"`
	Scope       string              `json:"scope_sha256"`
	Subject     string              `json:"subject_sha256"`
	Sequence    uint64              `json:"sequence"`
	PublishedAt int64               `json:"published_at"`
	Release     releaseinfo.Release `json:"release"`
}

// Evidence is an untrusted release bundle plus the separately read floor.
// Do not use any result until both the verifier and Read confirm it.
type Evidence struct {
	Floor     releaseinfo.Checkpoint
	SyncedAt  int64
	Metadata  []byte
	Signature []byte
	Manifest  []byte
	Config    []byte
}

// Reader's paths and expected identity are fixed by local commissioning,
// never request input or a candidate bundle. New does not derive or attest
// the actual running image, PostgreSQL schema, storage locality or custody.
type Reader struct {
	profileDir, inboxDir string
	policy               releaseinfo.Policy
	installed            releaseinfo.Installed
	scope                [32]byte
	requireReadOnly      bool
}

// New selects already admitted local paths and installed identity. They must
// be on trusted local storage, with an independently maintained floor and
// operator-controlled staging. Open does not make arbitrary network filesystems
// cancellable; admission must not point this reader at remote storage.
func New(profileDir, inboxDir string, expected releaseinfo.Policy, installed releaseinfo.Installed) (*Reader, error) {
	scope, ok := expected.ScopeID()
	if !ok || !validPath(profileDir) || !validPath(inboxDir) || profileDir == inboxDir ||
		strings.HasPrefix(profileDir, inboxDir+"/") || strings.HasPrefix(inboxDir, profileDir+"/") {
		return nil, errRefuse
	}
	return &Reader{profileDir: profileDir, inboxDir: inboxDir, policy: expected, installed: installed, scope: scope}, nil
}

// Mounted selects the public commissioning identity independently supplied
// by the operator. Both data directories must be read-only to this process.
// The caller has already validated the running binary and database profile.
func Mounted(trusted, inbox, identity, build string, schema uint32) (*Reader, releaseinfo.Policy, releaseinfo.Installed, error) {
	var p profile
	var policy releaseinfo.Policy
	var installed releaseinfo.Installed
	if len(identity) > 4096 || !canonical([]byte(identity), &p) || p.Format != profileFormat ||
		!lowerHex(p.PublicKey, policy.TrustedKey[:]) || p.InstalledImage.BuildID != build || build == "" ||
		p.InstalledSchema != schema || schema == 0 {
		return nil, policy, installed, errRefuse
	}
	policy.Repository = p.Repository
	installed = releaseinfo.Installed{Version: p.InstalledVersion, Image: p.InstalledImage, Schema: p.InstalledSchema}
	r, err := New(trusted, inbox, policy, installed)
	if err != nil {
		return nil, policy, installed, err
	}
	r.requireReadOnly = true
	return r, policy, installed, nil
}

func (d *directory) readOnly() bool {
	var fs unix.Statfs_t
	return unix.Fstatfs(d.fd, &fs) == nil && fs.Flags&unix.ST_RDONLY != 0
}

// Read invokes verify at most once and only while the owned shared lock
// remains held. The consumer must discard any result when Read returns false.
// Cooperating writers serialize through that same pre-existing lock. As in
// the standalone operator design, same-UID adversaries and privileged root
// are outside the local trust boundary.
func (r *Reader) Read(ctx context.Context, verify func(Evidence)) bool {
	if verify == nil {
		return false
	}
	return r.snapshot(ctx, syscall.LOCK_SH, func(e Evidence, _, _ *directory) bool {
		verify(e)
		return true
	})
}

func (r *Reader) snapshot(ctx context.Context, mode int, consume func(Evidence, *directory, *directory) bool) bool {
	return r.withFloor(ctx, mode, false, func(floor releaseinfo.Checkpoint, trusted, inbox *directory) bool {
		// A channel record supersedes the four offline files, including a
		// failed refresh. Never silently reuse a legacy offer after failure.
		ev := Evidence{Floor: floor}
		var st unix.Stat_t
		switch unix.Fstatat(inbox.fd, channelFile, &st, unix.AT_SYMLINK_NOFOLLOW) {
		case nil:
			raw, err := inbox.read(channelFile, MaxBundleBytes+128)
			var saved channelRecord
			if err != nil || !canonical(raw, &saved) || saved.SyncedAt <= 0 || saved.SyncedAt > time.Now().Unix() || !saved.Bundle.validSize() {
				return false
			}
			ev.SyncedAt = saved.SyncedAt
			ev.Metadata, ev.Signature, ev.Manifest, ev.Config = saved.Bundle.Metadata, saved.Bundle.Signature, saved.Bundle.Manifest, saved.Bundle.Config
		case unix.ENOENT:
			var err error
			if ev.Metadata, err = inbox.read("release.json", 4096); err != nil {
				return false
			}
			if ev.Signature, err = inbox.read("release.sig", 64); err != nil {
				return false
			}
			if ev.Manifest, err = inbox.read("manifest.json", 128*1024); err != nil {
				return false
			}
			if ev.Config, err = inbox.read("config.json", 256*1024); err != nil {
				return false
			}
		default:
			return false
		}
		return ctx.Err() == nil && trusted.current() && inbox.current() && consume(ev, trusted, inbox)
	})
}

func (r *Reader) withFloor(ctx context.Context, mode int, wait bool, consume func(releaseinfo.Checkpoint, *directory, *directory) bool) bool {
	if r == nil || ctx == nil || ctx.Err() != nil {
		return false
	}
	trusted, err := openPrivateDir(r.profileDir)
	if err != nil {
		return false
	}
	defer trusted.close()
	inbox, err := openPrivateDir(r.inboxDir)
	if err != nil {
		return false
	}
	defer inbox.close()
	if sameObject(trusted.id, inbox.id) || (r.requireReadOnly && (!trusted.readOnly() || !inbox.readOnly())) {
		return false
	}
	lock, err := trusted.open("update-check.lock", 0)
	if err != nil || !acquire(ctx, lock.fd, mode, wait) {
		return false
	}

	rawProfile, err := trusted.read("profile.json", 4096)
	if err != nil {
		return false
	}
	rawFloor, err := trusted.read("checkpoint.json", 4096)
	if err != nil {
		return false
	}
	var p profile
	var f checkpoint
	if !canonical(rawProfile, &p) || p.Format != profileFormat || !canonical(rawFloor, &f) || f.Format != checkpointFormat {
		return false
	}
	gotPolicy := releaseinfo.Policy{Repository: p.Repository}
	gotInstalled := releaseinfo.Installed{Version: p.InstalledVersion, Image: p.InstalledImage, Schema: p.InstalledSchema}
	var floor releaseinfo.Checkpoint
	if !lowerHex(p.PublicKey, gotPolicy.TrustedKey[:]) || gotPolicy != r.policy || gotInstalled != r.installed ||
		!lowerHex(f.Scope, floor.Scope[:]) || floor.Scope != r.scope || !lowerHex(f.Subject, floor.SubjectSHA[:]) {
		return false
	}
	floor.Sequence, floor.PublishedAt, floor.Release = f.Sequence, f.PublishedAt, f.Release
	if ctx.Err() != nil || !trusted.current() || !inbox.current() {
		return false
	}
	return consume(floor, trusted, inbox) && (!r.requireReadOnly || trusted.readOnly() && inbox.readOnly()) && ctx.Err() == nil && trusted.current() && inbox.current() && ctx.Err() == nil
}

func canonical(b []byte, to any) bool {
	// Allow exactly one optional terminal newline for local operator files.
	b = bytes.TrimSuffix(b, []byte{'\n'})
	if json.Unmarshal(b, to) != nil {
		return false
	}
	got, err := json.Marshal(to)
	return err == nil && bytes.Equal(got, b)
}

func lowerHex(s string, target []byte) bool {
	if len(s) != hex.EncodedLen(len(target)) {
		return false
	}
	n, err := hex.Decode(target, []byte(s))
	return err == nil && n == len(target) && hex.EncodeToString(target) == s
}

const safeOpen = syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC | syscall.O_NONBLOCK

type directory struct {
	path   string
	id     syscall.Stat_t
	fd     int
	leaves []leaf
}

type leaf struct {
	name string
	fd   int
	id   syscall.Stat_t
}

func validPath(s string) bool {
	return len(s) > 1 && len(s) <= 2048 && filepath.IsAbs(s) && filepath.Clean(s) == s && !strings.ContainsAny(s, "\r\n\x00")
}

func allowedAncestor(s syscall.Stat_t) bool {
	uid := uint32(os.Geteuid())
	return s.Mode&syscall.S_IFMT == syscall.S_IFDIR && (s.Uid == 0 || s.Uid == uid) &&
		(s.Mode&0022 == 0 || (s.Uid == 0 && s.Mode&syscall.S_ISVTX != 0))
}

func privateDirectory(s syscall.Stat_t) bool {
	m := s.Mode & 07777
	return s.Mode&syscall.S_IFMT == syscall.S_IFDIR && s.Uid == uint32(os.Geteuid()) && (m == 0700 || m == 0500)
}

func sameObject(a, b syscall.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino
}

// Check the actual named path without following *any* symlink, not merely
// the last component. All ancestors must be root/operator-owned and not
// writable by others (the only exception is a root-owned sticky directory).
// Authorization is still the separately trusted local operator, not a
// claim about user, Docker or database identity inferred from filesystem mode.
func openPrivateDir(path string) (*directory, error) {
	if !validPath(path) {
		return nil, errRefuse
	}
	pieces := strings.Split(path[1:], "/")
	fd, err := syscall.Open("/", safeOpen|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, errRefuse
	}
	retain := false
	defer func() {
		if !retain {
			_ = syscall.Close(fd)
		}
	}()
	var got syscall.Stat_t
	if syscall.Fstat(fd, &got) != nil || !allowedAncestor(got) {
		return nil, errRefuse
	}
	for i, part := range pieces {
		child, e := syscall.Openat(fd, part, safeOpen|syscall.O_DIRECTORY, 0)
		if e != nil {
			return nil, errRefuse
		}
		_ = syscall.Close(fd)
		fd = child
		if syscall.Fstat(fd, &got) != nil {
			return nil, errRefuse
		}
		if i == len(pieces)-1 {
			if !privateDirectory(got) {
				return nil, errRefuse
			}
		} else if !allowedAncestor(got) {
			return nil, errRefuse
		}
	}
	retain = true
	return &directory{path: path, fd: fd, id: got}, nil
}

func (d *directory) close() {
	for _, x := range d.leaves {
		_ = syscall.Close(x.fd)
	}
	_ = syscall.Close(d.fd)
}

func privateFile(s syscall.Stat_t, max int) bool {
	m := s.Mode & 07777
	return s.Mode&syscall.S_IFMT == syscall.S_IFREG && s.Uid == uint32(os.Geteuid()) &&
		(m == 0600 || m == 0400) && s.Nlink == 1 && s.Size >= 0 && s.Size <= int64(max)
}

func sameStat(a, b syscall.Stat_t) bool {
	return sameObject(a, b) && a.Mode == b.Mode && a.Uid == b.Uid && a.Gid == b.Gid && a.Nlink == b.Nlink &&
		a.Size == b.Size && a.Mtim == b.Mtim && a.Ctim == b.Ctim
}

func (d *directory) open(name string, max int) (leaf, error) {
	fd, err := syscall.Openat(d.fd, name, safeOpen, 0)
	if err != nil {
		return leaf{}, errRefuse
	}
	var got syscall.Stat_t
	if syscall.Fstat(fd, &got) != nil || !privateFile(got, max) {
		_ = syscall.Close(fd)
		return leaf{}, errRefuse
	}
	l := leaf{name: name, fd: fd, id: got}
	d.leaves = append(d.leaves, l)
	return l, nil
}

// Read through the pinned fd without creating another object that owns it.
// Exact snapshots and final descriptor/name readback reject a partial
// regular-file update, substitution or missing lock. The lock is shared by
// cooperating admitted local publishers; adversarial same-UID/privileged
// filesystem actors are explicitly outside this operator trust boundary.
func (d *directory) read(name string, max int) ([]byte, error) {
	l, err := d.open(name, max)
	if err != nil || l.id.Size == 0 {
		return nil, errRefuse
	}
	raw := make([]byte, int(l.id.Size)+1)
	n, err := syscall.Pread(l.fd, raw, 0)
	var after syscall.Stat_t
	if err != nil || n != int(l.id.Size) || syscall.Fstat(l.fd, &after) != nil || !sameStat(l.id, after) {
		return nil, errRefuse
	}
	return raw[:n], nil
}

func (d *directory) current() bool {
	var actual syscall.Stat_t
	if syscall.Fstat(d.fd, &actual) != nil || !privateDirectory(actual) || !sameStat(d.id, actual) {
		return false
	}
	named, err := openPrivateDir(d.path)
	if err != nil {
		return false
	}
	defer named.close()
	if !sameStat(d.id, named.id) {
		return false
	}
	for _, x := range d.leaves {
		if syscall.Fstat(x.fd, &actual) != nil || !sameStat(x.id, actual) {
			return false
		}
		again, err := named.open(x.name, int(x.id.Size))
		if err != nil || !sameStat(x.id, again.id) {
			return false
		}
	}
	return true
}

// A brief reader (e.g. an owner opening Updates) must not normally prevent
// revocation. Only the independent synchronizer can wait. Existing readers
// and the offline recorder retain their nonblocking behavior.
func acquire(ctx context.Context, fd, mode int, wait bool) bool {
	for attempt := 0; ; attempt++ {
		err := syscall.Flock(fd, mode|syscall.LOCK_NB)
		if err == nil {
			return true
		}
		if !wait || err != syscall.EWOULDBLOCK || attempt >= 20 {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(25 * time.Millisecond):
		}
	}
}
