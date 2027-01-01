//go:build linux

package localread

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/releaseinfo"
)

// One real-descriptor readback flow. The lab publisher and lab floor writer
// are separate fixture operations, never reachable from Reader or HTTP.
func TestReadbackVerifiedCurrentPendingDurableAvailable(t *testing.T) {
	root := t.TempDir()
	trusted, inbox := filepath.Join(root, "trusted"), filepath.Join(root, "inbox")
	for _, path := range []string{trusted, inbox} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal("private fixture directory")
		}
	}
	seed := sha256.Sum256([]byte("Huetix local readback fixture, not a release signer"))
	key := ed25519.NewKeyFromSeed(seed[:])
	policy := releaseinfo.Policy{Repository: "ghcr.io/example-test/huetix"}
	copy(policy.TrustedKey[:], key.Public().(ed25519.PublicKey))
	scope, ok := policy.ScopeID()
	if !ok {
		t.Fatal("fixture policy")
	}
	now := time.Now().UTC().Truncate(time.Second).Add(-time.Second)
	o, om, oc := image(t, strings.Repeat("ab", 20))
	n, nm, nc := image(t, strings.Repeat("cd", 20))
	installed := releaseinfo.Installed{Version: "1.8.0", Image: o, Schema: 22}
	first := releaseinfo.Metadata{Format: "huetix.selfhost.release.v1", Channel: "stable",
		Platform: "linux/amd64", Repository: policy.Repository, Sequence: 11,
		PublishedAt: now.Unix() - 60, ExpiresAt: now.Unix() + 60,
		Release: releaseinfo.Release{Version: installed.Version, Image: o, FromMin: 21, FromMax: 22, TargetSchema: 22}}
	next := first
	next.Sequence++
	next.PublishedAt++
	next.Release = releaseinfo.Release{Version: "1.9.0", Image: n, FromMin: 22, FromMax: 22, TargetSchema: 22}

	profileBytes := encode(t, profile{Format: profileFormat, Repository: policy.Repository,
		PublicKey: hex.EncodeToString(policy.TrustedKey[:]), InstalledVersion: installed.Version,
		InstalledImage: installed.Image, InstalledSchema: installed.Schema})
	initialFloor := releaseinfo.Checkpoint{Scope: scope, SubjectSHA: sha256.Sum256(encode(t, first)),
		Sequence: first.Sequence, PublishedAt: first.PublishedAt, Release: first.Release}
	floorBytes := func(f releaseinfo.Checkpoint) []byte {
		return encode(t, checkpoint{Format: checkpointFormat, Scope: hex.EncodeToString(f.Scope[:]),
			Subject: hex.EncodeToString(f.SubjectSHA[:]), Sequence: f.Sequence, PublishedAt: f.PublishedAt, Release: f.Release})
	}
	lock := filepath.Join(trusted, "update-check.lock")
	checkpoint := filepath.Join(trusted, "checkpoint.json")
	write(t, trusted, "update-check.lock", nil)
	write(t, trusted, "profile.json", profileBytes)
	write(t, trusted, "checkpoint.json", floorBytes(initialFloor))
	bundle := func(m releaseinfo.Metadata, manifest, config []byte) Evidence {
		payload := encode(t, m)
		return Evidence{Metadata: payload, Signature: ed25519.Sign(key, append(
			[]byte("huetix/selfhost/release-metadata/v1\x00"), payload...)), Manifest: manifest, Config: config}
	}
	stage := func(e Evidence) {
		t.Helper()
		for name, b := range map[string][]byte{"release.json": e.Metadata, "release.sig": e.Signature,
			"manifest.json": e.Manifest, "config.json": e.Config} {
			write(t, inbox, name, b)
		}
	}
	stage(bundle(first, om, oc))
	makeReader := func() *Reader {
		t.Helper()
		r, err := New(trusted, inbox, policy, installed)
		if err != nil {
			t.Fatal("admitted local reader")
		}
		return r
	}
	mounted, _, _, err := Mounted(trusted, inbox, string(profileBytes), installed.Image.BuildID, installed.Schema)
	if err != nil || mounted.Read(t.Context(), func(Evidence) { t.Fatal("writable operator storage reached owner") }) {
		t.Fatal("expected read-only mounts")
	}
	if _, _, _, err = Mounted(trusted, inbox, string(profileBytes), n.BuildID, installed.Schema); err == nil {
		t.Fatal("build mismatch")
	}
	if _, _, _, err = Mounted(trusted, inbox, string(profileBytes), installed.Image.BuildID, installed.Schema+1); err == nil {
		t.Fatal("schema mismatch")
	}
	r := makeReader()
	observe := func(at time.Time, want releaseinfo.State, durable releaseinfo.Checkpoint, pending bool, wantVisible string) {
		t.Helper()
		verifyCalls := 0
		got := ""
		if !r.Read(context.Background(), func(e Evidence) {
			verifyCalls++
			if e.Floor != durable {
				t.Fatal("reader did not use the exact real durable fixture floor")
			}
			v, p := releaseinfo.Check(policy, installed, e.Floor, at, e.Metadata, e.Signature, e.Manifest, e.Config)
			if v.State != want || (p != (releaseinfo.Checkpoint{}) && p != durable) != pending {
				t.Fatal("unexpected verified versus independently durable state")
			}
			if p != (releaseinfo.Checkpoint{}) && p == durable && v.State == releaseinfo.Available {
				got = v.CandidateVersion
			}
		}) || verifyCalls != 1 || got != wantVisible {
			t.Fatal("incorrect readback callbacks or displayed version")
		}
	}
	observe(now, releaseinfo.Current, initialFloor, false, "")
	t.Log("CURRENT_WITH_ORIGINAL_FLOOR")

	e := bundle(next, nm, nc)
	stage(e)
	observe(now, releaseinfo.Available, initialFloor, true, "")
	if got, err := os.ReadFile(checkpoint); err != nil || !bytes.Equal(got, floorBytes(initialFloor)) {
		t.Fatal("readback advanced its own floor")
	}
	t.Log("VERIFIED_PENDING_WITHOUT_VISIBLE_CANDIDATE")
	if _, ok := r.offer(t.Context(), func() time.Time { return now }); ok {
		t.Fatal("pending offer exposed")
	}

	// The fixture operator independently verifies the publisher notice
	// against its previously commissioned floor; it consumes no Reader or
	// HTTP output. Hold the exact same lock, advance in a private file,
	// fsync the file, rename, fsync its directory, and fail closed if uncertain.
	check, accepted := releaseinfo.Check(policy, installed, initialFloor, now,
		e.Metadata, e.Signature, e.Manifest, e.Config)
	if check.State != releaseinfo.Available || accepted.Sequence != 12 || accepted == initialFloor {
		t.Fatal("fixture operator did not independently verify the new floor")
	}
	commit := func() {
		t.Helper()
		fd, err := syscall.Open(lock, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal("operator fixture lock")
		}
		defer syscall.Close(fd)
		if syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB) != nil {
			t.Fatal("operator fixture writer unavailable")
		}
		if r.Read(context.Background(), func(Evidence) { t.Fatal("read during exclusive custody") }) {
			t.Fatal("reader bypassed the operator lock")
		}
		file, err := os.CreateTemp(trusted, ".fixture-floor-")
		if err != nil {
			t.Fatal("fixture writer could not stage its private file")
		}
		defer os.Remove(file.Name())
		if _, err := file.Write(floorBytes(accepted)); err != nil {
			file.Close()
			t.Fatal("fixture write")
		}
		syncErr, closeErr := file.Sync(), file.Close()
		if syncErr != nil || closeErr != nil || os.Rename(file.Name(), checkpoint) != nil {
			t.Fatal("fixture atomic commit")
		}
		dir, err := os.Open(trusted)
		if err != nil {
			t.Fatal("fixture directory sync open")
		}
		defer dir.Close()
		if err := dir.Sync(); err != nil {
			t.Fatal("fixture durable directory sync")
		}
	}
	commit()
	r = makeReader() // Observe a fresh reader, not a prior in-memory decision.
	observe(now, releaseinfo.Available, accepted, false, "1.9.0")
	observe(time.Unix(next.ExpiresAt, 0), releaseinfo.Stale, accepted, false, "")
	t.Log("AVAILABLE_AFTER_EXACT_FSYNC_THEN_STALE")
	if got, ok := r.offer(t.Context(), func() time.Time { return now }); !ok || got.Image != policy.Repository+"@"+n.ManifestDigest || got.Build != n.BuildID || got.Version != next.Release.Version {
		t.Fatal("missing signed target")
	}
	if _, ok := r.offer(t.Context(), func() time.Time { return time.Unix(next.ExpiresAt, 0) }); ok {
		t.Fatal("expired offer exposed")
	}
	if got, err := os.ReadFile(filepath.Join(trusted, "profile.json")); err != nil || !bytes.Equal(got, profileBytes) {
		t.Fatal("fixture installed identity changed")
	}

	// A substituted copied floor is not enough, even with a cooperating
	// process profile and a valid publisher signature.
	otherInstalled := installed
	otherInstalled.Schema++
	bad, err := New(trusted, inbox, policy, otherInstalled)
	if err != nil || bad.Read(context.Background(), func(Evidence) { t.Fatal("wrong installed identity reached verifier") }) {
		t.Fatal("reader did not enforce the separately admitted identity")
	}
	if !r.Read(context.Background(), func(Evidence) { /* no mutation */ }) {
		t.Fatal("control before substituted leaf")
	}
	if r.Read(context.Background(), func(Evidence) {
		// Simulate a non-cooperating rename in this disposable lab only.
		write(t, trusted, ".substitute", floorBytes(accepted))
		if os.Rename(filepath.Join(trusted, ".substitute"), checkpoint) != nil {
			t.Fatal("could not replace the named fixture leaf")
		}
	}) {
		t.Fatal("callback result accepted after checkpoint identity changed")
	}
	pin := sha256.Sum256(profileBytes)
	checkRecord := func(want releaseinfo.State) {
		t.Helper()
		v := record(context.Background(), trusted, inbox, hex.EncodeToString(pin[:]), func() time.Time { return now })
		if v.State != want || (want != releaseinfo.Available && v.CandidateVersion != "") {
			t.Fatalf("record: %+v, want %s", v, want)
		}
	}
	newer := next
	newer.Sequence++
	newer.PublishedAt++
	staged := bundle(newer, nm, nc)
	stage(staged)
	if !r.Read(context.Background(), func(Evidence) { checkRecord(releaseinfo.Unavailable) }) {
		t.Fatal("shared lease lost")
	}
	if record(context.Background(), trusted, inbox, strings.Repeat("1", 64), time.Now).State != releaseinfo.Unavailable {
		t.Fatal("unadmitted profile")
	}
	invalid := staged
	invalid.Signature = make([]byte, 64)
	stage(invalid)
	checkRecord(releaseinfo.Unverified)
	observe(now, releaseinfo.Unverified, accepted, false, "")
	stage(staged)
	checkRecord(releaseinfo.Available)
	checkRecord(releaseinfo.Available)
	accepted.Sequence = newer.Sequence
	accepted.PublishedAt = newer.PublishedAt
	accepted.SubjectSHA = sha256.Sum256(staged.Metadata)
	r = makeReader()
	observe(now, releaseinfo.Available, accepted, false, "1.9.0")
	stage(e)
	checkRecord(releaseinfo.Downgrade)
	observe(now, releaseinfo.Downgrade, accepted, false, "")
	t.Log("RECORD_EXCLUSIVE_DURABLE_RETRY_RESTART_NO_DOWNGRADE")

	// The new static channel and the previous four files share the floor.
	newer.Sequence++
	newer.History = []releaseinfo.Change{{Version: "1.9.0", Summary: "Reports"}}
	signed := bundle(newer, nm, nc)
	wire := Bundle{Metadata: signed.Metadata, Signature: signed.Signature, Manifest: nm, Config: nc}
	good := encode(t, wire)
	sync := func(raw []byte, expected releaseinfo.State) {
		t.Helper()
		got := acceptBundle(t.Context(), trusted, inbox, hex.EncodeToString(pin[:]), raw, func() time.Time { return now })
		if got.State != expected {
			t.Fatalf("sync %s, want %s", got.State, expected)
		}
	}
	if !r.Read(t.Context(), func(Evidence) { sync(good, releaseinfo.Unavailable) }) {
		t.Fatal("reader lost lease")
	}
	sync(good, releaseinfo.Available)
	accepted.SubjectSHA = sha256.Sum256(signed.Metadata)
	accepted.Sequence = newer.Sequence
	r = makeReader()
	observe(now, releaseinfo.Available, accepted, false, "1.9.0")
	sync(good, releaseinfo.Available)
	if !r.Read(t.Context(), func(e Evidence) {
		if e.SyncedAt != now.Unix() {
			t.Fatal("missing channel sync time")
		}
	}) {
		t.Fatal("no sync data")
	}
	if _, ok := r.offer(t.Context(), func() time.Time { return now }); !ok {
		t.Fatal("missing exact offer after sync")
	}
	keyPin := hex.EncodeToString(pin[:])
	if _, ok := NextProfile(t.Context(), trusted, inbox, keyPin, "different"); ok {
		t.Fatal("switched release")
	}
	profileOut, ok := NextProfile(t.Context(), trusted, inbox, keyPin, policy.Repository+"@"+n.ManifestDigest)
	var admission profile
	if !ok || !canonical(profileOut, &admission) || admission.InstalledImage != n || admission.InstalledVersion != newer.Release.Version || admission.InstalledSchema != 22 || admission.PublicKey != hex.EncodeToString(policy.TrustedKey[:]) {
		t.Fatal("next profile")
	}
	stage(signed)
	if !Offline(t.Context(), trusted, inbox, keyPin) || !Offline(t.Context(), trusted, inbox, keyPin) {
		t.Fatal("offline handoff")
	}
	observe(now, releaseinfo.Available, accepted, false, "1.9.0")
	if !r.Read(t.Context(), func(e Evidence) {
		if e.SyncedAt != 0 {
			t.Fatal("still using online cache")
		}
	}) {
		t.Fatal("offline snapshot")
	}
	sync(good, releaseinfo.Available)
	// A short shared lease cannot leave a stale positive result on failure.
	done := make(chan releaseinfo.Result, 1)
	if !r.Read(t.Context(), func(Evidence) {
		go func() { done <- AcceptBundle(t.Context(), trusted, inbox, keyPin, nil) }()
		time.Sleep(50 * time.Millisecond)
	}) {
		t.Fatal("shared snapshot")
	}
	if (<-done).State != releaseinfo.Unavailable {
		t.Fatal("failed channel")
	}
	if r.Read(t.Context(), func(Evidence) { t.Fatal("offline file fallback") }) {
		t.Fatal("failed refresh retained offer")
	}
	sync(append(good, good...), releaseinfo.Unavailable)
	sync(encode(t, Bundle{Metadata: staged.Metadata, Signature: staged.Signature, Manifest: nm, Config: nc}), releaseinfo.Downgrade)
	wire.Signature[0] ^= 1
	sync(encode(t, wire), releaseinfo.Unverified)
	sync(good, releaseinfo.Available)
	observe(now, releaseinfo.Available, accepted, false, "1.9.0")
	// A synthetic candidate arriving with a purported floor in the
	// inbox must not heal a missing independently trusted checkpoint.
	write(t, inbox, "checkpoint.json", floorBytes(accepted))
	if err := os.Remove(checkpoint); err != nil {
		t.Fatal("could not remove the marked fixture floor")
	}
	checkRecord(releaseinfo.Unavailable)
	sync(good, releaseinfo.Unavailable)
	if r.Read(context.Background(), func(Evidence) { t.Fatal("candidate inbox registered its own floor") }) {
		t.Fatal("reader fell back to an inbox floor")
	}
}

func encode(t *testing.T, v any) []byte {
	t.Helper()
	b, e := json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}
	return b
}

func write(t *testing.T, dir, name string, b []byte) {
	t.Helper()
	if os.WriteFile(filepath.Join(dir, name), b, 0600) != nil {
		t.Fatal("could not prepare owned fixture")
	}
}

func digest(b []byte) string { h := sha256.Sum256(b); return "sha256:" + hex.EncodeToString(h[:]) }

func image(t *testing.T, b string) (releaseinfo.Image, []byte, []byte) {
	t.Helper()
	cfg := encode(t, map[string]any{"os": "linux", "architecture": "amd64",
		"rootfs": map[string]any{"type": "layers", "diff_ids": []string{digest([]byte("local synthetic layer"))}},
		"config": map[string]any{"User": "10001:10001", "Env": []string{"HUETIX_RUNTIME_MODE=gateway"},
			"Entrypoint": []string{"/usr/local/bin/huetix"}, "Cmd": []string{"start"},
			"Labels": map[string]string{"org.opencontainers.image.revision": b}}})
	manifest := encode(t, map[string]any{"mediaType": "application/vnd.oci.image.manifest.v1+json", "schemaVersion": 2,
		"layers": []any{map[string]any{"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip", "digest": digest([]byte("local archive")), "size": 48}},
		"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "digest": digest(cfg), "size": len(cfg)}})
	return releaseinfo.Image{BuildID: b, ManifestDigest: digest(manifest), ConfigDigest: digest(cfg)}, manifest, cfg
}
