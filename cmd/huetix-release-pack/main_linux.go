//go:build linux

// Offline publisher tool. Never shipped in the gateway. The caller supplies
// an approved local release plan, the two OCI documents and a PUBLIC key.
// No registry access, key generation, signing, upload, or operator state.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/releaseinfo"
	"github.com/smisla-net/huetix/backend/gateway/releaseinfo/localread"
)

func main() {
	if len(os.Args) != 4 || (os.Args[1] != "request" && os.Args[1] != "pack") {
		fmt.Fprintln(os.Stderr, "usage: huetix-release-pack request|pack INPUT_DIR NEW_OUTPUT_DIR")
		os.Exit(2)
	}
	if err := build(os.Args[1], os.Args[2], os.Args[3], time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "release package refused:", err)
		os.Exit(1)
	}
}

func read(dir, name string, limit int64) ([]byte, error) {
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(b) == 0 || int64(len(b)) > limit {
		return nil, errors.New("invalid " + name)
	}
	return b, nil
}

func build(mode, dir, out string, now time.Time) error {
	body, err := read(dir, "release.json", 4096)
	if err != nil {
		return err
	}
	body = bytes.TrimSuffix(body, []byte{'\n'})
	var m releaseinfo.Metadata
	if json.Unmarshal(body, &m) != nil {
		return errors.New("release plan")
	}
	canonical, err := json.Marshal(m)
	if err != nil || !bytes.Equal(canonical, body) {
		return errors.New("noncanonical release plan")
	}
	payload := append([]byte("huetix/selfhost/release-metadata/v1\x00"), body...)
	if mode == "request" {
		if err := os.Mkdir(out, 0700); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(out, "signing-input.bin"), payload, 0600)
	}
	key, err := read(dir, "publisher.hex", 65)
	if err != nil {
		return err
	}
	public := string(bytes.TrimSuffix(key, []byte{'\n'}))
	policy := releaseinfo.Policy{Repository: m.Repository}
	if n, err := hex.Decode(policy.TrustedKey[:], []byte(public)); err != nil || n != len(policy.TrustedKey) || hex.EncodeToString(policy.TrustedKey[:]) != public {
		return errors.New("publisher public key")
	}
	bundle := localread.Bundle{Metadata: body}
	if bundle.Signature, err = read(dir, "release.sig", 64); err != nil {
		return err
	}
	if bundle.Manifest, err = read(dir, "manifest.json", 128<<10); err != nil {
		return err
	}
	if bundle.Config, err = read(dir, "config.json", 256<<10); err != nil {
		return err
	}

	// This is the publisher's independently approved factory image, never
	// an incoming notice or a replacement for an installation's live floor.
	scope, ok := policy.ScopeID()
	if !ok {
		return errors.New("repository or publisher")
	}
	installed := releaseinfo.Installed{Version: m.Release.Version, Image: m.Release.Image, Schema: m.Release.TargetSchema}
	checkpoint := releaseinfo.Checkpoint{Scope: scope, SubjectSHA: sha256.Sum256(body), Sequence: m.Sequence, PublishedAt: m.PublishedAt, Release: m.Release}
	state, verified := releaseinfo.Check(policy, installed, checkpoint, now, body, bundle.Signature, bundle.Manifest, bundle.Config)
	if state.State != releaseinfo.Current || verified != checkpoint {
		return errors.New("check signature, dates, schema and image digests")
	}
	profile, floor, err := localread.PublisherFiles(policy, installed, checkpoint)
	if err != nil {
		return err
	}
	data, err := json.Marshal(bundle)
	if err != nil || len(data) > localread.MaxBundleBytes {
		return errors.New("bundle too large")
	}
	if err = os.Mkdir(out, 0700); err != nil {
		return err
	}
	for file, b := range map[string][]byte{"profile.json": profile, "initial-checkpoint.json": floor, "stable.json": data} {
		if err = os.WriteFile(filepath.Join(out, file), b, 0600); err != nil {
			return err
		}
	}
	fmt.Printf("profile.json sha256 %x\ninitial-checkpoint.json sha256 %x\n", sha256.Sum256(profile), sha256.Sum256(floor))
	return nil
}
