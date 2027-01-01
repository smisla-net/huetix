//go:build linux

package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/releaseinfo"
	"github.com/smisla-net/huetix/backend/gateway/releaseinfo/localread"
)

// The release signer lives outside both tools. Exercise the exact factory
// profile, subsequent static file and handoff without any registry or keys
// from the developer environment.
func TestPublisherToInstalledObserver(t *testing.T) {
	root := t.TempDir()
	trusted, inbox := filepath.Join(root, "trusted"), filepath.Join(root, "inbox")
	for _, dir := range []string{trusted, inbox} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	key, signer, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	put := func(dir, name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	get := func(dir, name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	encode := func(x any) []byte {
		b, err := json.Marshal(x)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	digest := func(b []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(b)) }
	now := time.Now()
	repo := "registry.example.org/huetix/stock"
	var pin string
	for i := 1; i <= 2; i++ {
		revision := strings.Repeat(fmt.Sprint(i), 40)
		cfg := encode(map[string]any{"architecture": "amd64", "os": "linux", "rootfs": map[string]any{"type": "layers", "diff_ids": []string{digest([]byte(revision))}},
			"config": map[string]any{"User": "10001:10001", "Entrypoint": []string{"/usr/local/bin/huetix"}, "Cmd": []string{"start"},
				"Env": []string{"HUETIX_RUNTIME_MODE=gateway"}, "Labels": map[string]string{"org.opencontainers.image.revision": revision}}})
		mf := encode(map[string]any{"mediaType": "application/vnd.oci.image.manifest.v1+json", "schemaVersion": 2,
			"config": map[string]any{"mediaType": "application/vnd.oci.image.config.v1+json", "size": len(cfg), "digest": digest(cfg)},
			"layers": []any{map[string]any{"mediaType": "application/vnd.oci.image.layer.v1.tar", "size": 40, "digest": digest([]byte(revision))}}})
		version := fmt.Sprintf("1.%d.0", i)
		body := encode(releaseinfo.Metadata{Format: "huetix.selfhost.release.v1", Channel: "stable", Platform: "linux/amd64",
			Repository: repo, Sequence: uint64(i), PublishedAt: now.Unix() - 1, ExpiresAt: now.Unix() + 3600,
			Release: releaseinfo.Release{Version: version, FromMin: 22, FromMax: 22, TargetSchema: 22,
				Image: releaseinfo.Image{BuildID: revision, ManifestDigest: digest(mf), ConfigDigest: digest(cfg)}},
			History: []releaseinfo.Change{{Version: version, Summary: "Проверка выпуска"}}})
		put(root, "release.json", body)
		put(root, "manifest.json", mf)
		put(root, "config.json", cfg)
		put(root, "publisher.hex", []byte(hex.EncodeToString(key)))
		req, out := filepath.Join(root, "request"+version), filepath.Join(root, "out"+version)
		if err := build("request", root, req, now); err != nil {
			t.Fatal(err)
		}
		put(root, "release.sig", make([]byte, 64))
		if build("pack", root, out, now) == nil {
			t.Fatal("published with wrong signature")
		}
		put(root, "release.sig", ed25519.Sign(signer, get(req, "signing-input.bin")))
		if err := build("pack", root, out, now); err != nil {
			t.Fatal(err)
		}
		identity := get(out, "profile.json")
		if i == 1 {
			put(trusted, "profile.json", identity)
			put(trusted, "checkpoint.json", get(out, "initial-checkpoint.json"))
			put(trusted, "update-check.lock", nil)
			pin = fmt.Sprintf("%x", sha256.Sum256(identity))
		}
		got := localread.AcceptBundle(t.Context(), trusted, inbox, pin, get(out, "stable.json"))
		if i == 1 && got.State != releaseinfo.Current || i == 2 && got.State != releaseinfo.Available {
			t.Fatal(got.State)
		}
		if i == 2 {
			next, ok := localread.NextProfile(t.Context(), trusted, inbox, pin, repo+"@"+digest(mf))
			if !ok || !bytes.Equal(next, identity) {
				t.Fatal("verified next profile does not match independent package")
			}
		}
	}
}
