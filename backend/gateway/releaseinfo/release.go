// Package releaseinfo verifies update availability for a separately admitted
// self-hosted Simple M0 installation. It does not fetch, install, persist,
// choose a trust root, or authorize a release action.
package releaseinfo

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	format             = "huetix.selfhost.release.v1"
	channel            = "stable"
	platform           = "linux/amd64"
	signatureDomain    = "huetix/selfhost/release-metadata/v1\x00"
	scopeDomain        = "huetix/selfhost/release-scope/v1\x00"
	maxMetadata        = 4096
	maxValiditySeconds = 14 * 24 * 60 * 60
)

var packageName = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?(/[a-z0-9]+([._-][a-z0-9]+)*)+$`)

// ValidRepository checks the registry and path without a tag or digest.
// A valid name still needs an independent operator pin.
func ValidRepository(name string) bool {
	return len(name) <= 128 && packageName.MatchString(name)
}

// Policy and Installed come from the admitted self-host operator profile,
// not the metadata service, browser, request arguments, or a mutable
// tag. A zero key, placeholder build, or unknown profile is unavailable.
// This narrow first-protocol version has no in-band key rotation.
type Policy struct {
	Repository string
	TrustedKey [ed25519.PublicKeySize]byte
}

type Image struct {
	BuildID        string `json:"build_sha"`
	ManifestDigest string `json:"manifest_digest"`
	ConfigDigest   string `json:"config_digest"`
}

type Installed struct {
	Version string
	Image   Image
	Schema  uint32
}

type Release struct {
	Version      string `json:"version"`
	Image        Image  `json:"image"`
	FromMin      uint32 `json:"from_min_schema"`
	FromMax      uint32 `json:"from_max_schema"`
	TargetSchema uint32 `json:"target_schema"`
}

// Change is signed display text only, never a link, HTML or a command.
type Change struct {
	Version string `json:"version"`
	Summary string `json:"summary"`
}

func validChanges(changes []Change, latest string) bool {
	if len(changes) > 6 {
		return false
	}
	var previous version
	for i, c := range changes {
		v, ok := parseVersion(c.Version)
		if !ok || (i == 0 && c.Version != latest) || (i > 0 && v.compare(previous) >= 0) ||
			len(c.Summary) == 0 || len(c.Summary) > 400 || strings.TrimSpace(c.Summary) != c.Summary ||
			strings.IndexFunc(c.Summary, func(r rune) bool {
				return !unicode.IsPrint(r) || r == '<' || r == '>'
			}) != -1 {
			return false
		}
		previous = v
	}
	return true
}

// Metadata is a canonical stdlib JSON object with these ordered fields,
// no insignificant whitespace, no trailing data. Omit history when empty.
// The detached Ed25519 signature covers the domain and the complete payload.
type Metadata struct {
	Format      string   `json:"format"`
	Channel     string   `json:"channel"`
	Platform    string   `json:"platform"`
	Repository  string   `json:"repository"`
	Sequence    uint64   `json:"sequence"`
	PublishedAt int64    `json:"published_at"` // Unix seconds, UTC
	ExpiresAt   int64    `json:"expires_at"`
	Release     Release  `json:"release"`
	History     []Change `json:"history,omitempty"`
}

// Checkpoint is a previously accepted, independently stored high-water
// mark (or the checker's commissioned initial floor). It is not supplied
// by the metadata transport. Never generate a missing floor from Check's
// untrusted input, reset it on restart, or restore it along with old PG.
// No file/database writer is implemented here.
type Checkpoint struct {
	Scope       [sha256.Size]byte
	SubjectSHA  [sha256.Size]byte
	Sequence    uint64
	PublishedAt int64
	Release     Release
}

type State string

const (
	Unavailable      State = "unavailable"
	Unverified       State = "unverified"
	Stale            State = "stale"
	Downgrade        State = "downgrade_or_conflict"
	ArtifactMismatch State = "artifact_mismatch"
	Incompatible     State = "incompatible"
	Current          State = "current"
	Available        State = "available"
)

// Result is the safe release status exposed to the owner cabinet. It
// never includes an unverified candidate version, URLs, keys, manifests,
// source errors, config contents, or instructions to install anything.
type Result struct {
	State            State  `json:"state"`
	InstalledVersion string `json:"installed_version,omitempty"`
	CandidateVersion string `json:"candidate_version,omitempty"`
}

// ScopeID binds the external durable floor to the immutable v1 release
// namespace and pinned key. Do not use it as proof of key provisioning.
func (p Policy) ScopeID() ([sha256.Size]byte, bool) {
	if !ValidRepository(p.Repository) ||
		p.TrustedKey == ([ed25519.PublicKeySize]byte{}) ||
		p.TrustedKey == ([ed25519.PublicKeySize]byte{1}) {
		return [sha256.Size]byte{}, false
	}
	h := sha256.New()
	h.Write([]byte(scopeDomain))
	h.Write([]byte(p.Repository))
	h.Write([]byte{0})
	h.Write(p.TrustedKey[:])
	var out [sha256.Size]byte
	copy(out[:], h.Sum(nil))
	return out, true
}

// Check compares an exact signed candidate with the independently bound
// installed identity, clock, floor and exact OCI manifest/config bytes. A
// nonzero returned checkpoint must be persisted by an authorized
// caller even on Incompatible, under one owner lock. Publish Current,
// Available or Incompatible only after that caller proves the exact
// monotone persistence outcome. This pure function does not bless a
// non-monotone caller, the image's presence in a registry, or its layers.
func Check(p Policy, installed Installed, floor Checkpoint, now time.Time,
	payload, signature, manifest, config []byte) (Result, Checkpoint) {
	out := Result{State: Unavailable}
	none := Checkpoint{}
	scope, public := p.ScopeID()
	installedVersion, versionOK := parseVersion(installed.Version)
	floorVersion, floorOK := parseVersion(floor.Release.Version)
	unix := now.Unix()
	if !public || !versionOK || !floorOK || !installed.Image.valid() || installed.Schema == 0 ||
		now.IsZero() || unix <= 0 || floor.Scope != scope || floor.Sequence == 0 ||
		floor.SubjectSHA == ([sha256.Size]byte{}) || floor.PublishedAt <= 0 || floor.PublishedAt > unix ||
		!floor.Release.valid() || floorVersion.compare(installedVersion) < 0 ||
		(floorVersion == installedVersion && floor.Release.Image != installed.Image) {
		return out, none
	}
	out.InstalledVersion = installed.Version
	out.State = Unverified
	if len(payload) == 0 || len(payload) > maxMetadata || len(signature) != ed25519.SignatureSize {
		return out, none
	}
	// Verify and parse the same bounded immutable snapshot.
	signed := make([]byte, len(signatureDomain)+len(payload))
	copy(signed, signatureDomain)
	copy(signed[len(signatureDomain):], payload)
	if !ed25519.Verify(p.TrustedKey[:], signed, signature) {
		return out, none
	}
	wire := signed[len(signatureDomain):]
	var m Metadata
	if json.Unmarshal(wire, &m) != nil || m.Format != format || m.Channel != channel ||
		m.Platform != platform || m.Repository != p.Repository || m.Sequence == 0 ||
		!m.Release.valid() || !validChanges(m.History, m.Release.Version) {
		return out, none
	}
	normal, err := json.Marshal(m)
	// Exact reencoding excludes unknown, omitted, re-ordered, duplicate and
	// alternative members/representations even from a signed producer.
	if err != nil || !bytes.Equal(normal, wire) {
		return out, none
	}
	if m.PublishedAt <= 0 || m.PublishedAt > unix || m.ExpiresAt <= unix ||
		m.ExpiresAt <= m.PublishedAt || m.ExpiresAt-m.PublishedAt > maxValiditySeconds {
		out.State = Stale
		return out, none
	}

	v, _ := parseVersion(m.Release.Version)
	subject := sha256.Sum256(wire)
	if m.Sequence < floor.Sequence || m.PublishedAt < floor.PublishedAt ||
		(m.Sequence == floor.Sequence && (subject != floor.SubjectSHA ||
			m.Release != floor.Release || m.PublishedAt != floor.PublishedAt)) ||
		v.compare(floorVersion) < 0 || v.compare(installedVersion) < 0 ||
		(v == floorVersion && m.Release != floor.Release) ||
		(v == installedVersion && m.Release.Image != installed.Image) {
		out.State = Downgrade
		return out, none
	}
	if !matchOCI(m.Release.Image, manifest, config) {
		out.State = ArtifactMismatch
		return out, none
	}
	newFloor := Checkpoint{Scope: scope, SubjectSHA: subject, Sequence: m.Sequence,
		PublishedAt: m.PublishedAt, Release: m.Release}
	out.CandidateVersion = m.Release.Version
	switch {
	case v == installedVersion && installed.Schema == m.Release.TargetSchema:
		out.State = Current
	case v == installedVersion, installed.Schema < m.Release.FromMin, installed.Schema > m.Release.FromMax:
		out.State = Incompatible
	default:
		out.State = Available
	}
	return out, newFloor
}

type version [3]uint32

func parseVersion(v string) (version, bool) {
	var out version
	if len(v) < 5 || len(v) > 32 {
		return out, false
	}
	p := strings.Split(v, ".")
	if len(p) != len(out) {
		return out, false
	}
	for i, s := range p {
		if len(s) == 0 || len(s) > 10 || (len(s) > 1 && s[0] == '0') {
			return version{}, false
		}
		for j := range len(s) {
			if s[j] < '0' || s[j] > '9' {
				return version{}, false
			}
		}
		n, err := strconv.ParseUint(s, 10, 32)
		if err != nil {
			return version{}, false
		}
		out[i] = uint32(n)
	}
	return out, out != (version{})
}

func (v version) compare(w version) int {
	for i, x := range v {
		if x < w[i] {
			return -1
		}
		if x > w[i] {
			return 1
		}
	}
	return 0
}

func lowerHex(s string) bool {
	for _, c := range []byte(s) {
		if !('0' <= c && c <= '9') && !('a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

func digestValid(s string) bool {
	return len(s) == len("sha256:")+sha256.Size*2 && strings.HasPrefix(s, "sha256:") &&
		lowerHex(s[len("sha256:"):]) && s[len("sha256:"):] != strings.Repeat("0", sha256.Size*2)
}

func contentDigest(b []byte) string {
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

func (i Image) valid() bool {
	return len(i.BuildID) == 40 && lowerHex(i.BuildID) && i.BuildID != strings.Repeat("0", 40) &&
		digestValid(i.ManifestDigest) && digestValid(i.ConfigDigest) && i.ManifestDigest != i.ConfigDigest
}

func (r Release) valid() bool {
	_, v := parseVersion(r.Version)
	return v && r.Image.valid() && r.FromMin > 0 && r.FromMin <= r.FromMax && r.FromMax <= r.TargetSchema
}
