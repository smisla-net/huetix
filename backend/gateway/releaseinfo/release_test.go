package releaseinfo

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type sample struct {
	p                Policy
	installed        Installed
	floor            Checkpoint
	at               time.Time
	m                Metadata
	signer           ed25519.PrivateKey
	manifest, config []byte
}

func jsonBytes(t *testing.T, v any) []byte {
	t.Helper()
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sampleImage(t *testing.T, revision, os, arch, runtime string) (Image, []byte, []byte) {
	t.Helper()
	content := jsonBytes(t, map[string]any{
		"os": os, "architecture": arch,
		"rootfs": map[string]any{"type": "layers", "diff_ids": []string{contentDigest([]byte("synthetic uncompressed layer"))}},
		"config": map[string]any{"User": "10001:10001", "Entrypoint": []string{"/usr/local/bin/huetix"},
			"Cmd": []string{"start"}, "Env": []string{"PATH=/usr/bin:/bin", runtime},
			"Labels": map[string]string{revisionLabel: revision}},
	})
	img, manifest := manifestForConfig(t, revision, content)
	return img, manifest, content
}

func manifestForConfig(t *testing.T, revision string, cfg []byte) (Image, []byte) {
	t.Helper()
	c := contentDigest(cfg)
	mf := jsonBytes(t, map[string]any{"schemaVersion": 2, "mediaType": manifestType,
		"layers": []any{map[string]any{"size": 512, "digest": contentDigest([]byte("synthetic compressed layer")),
			"mediaType": layerType + "+gzip"}},
		"config": map[string]any{"size": len(cfg), "digest": c, "mediaType": configType}})
	return Image{BuildID: revision, ManifestDigest: contentDigest(mf), ConfigDigest: c}, mf
}

func makeSample(t *testing.T) sample {
	t.Helper()
	seed := sha256.Sum256([]byte("synthetic Huetix release info fixture; never a publisher key"))
	priv := ed25519.NewKeyFromSeed(seed[:])
	s := sample{p: Policy{Repository: "ghcr.io/fixture-org/huetix-gateway"},
		signer: priv, at: time.Unix(1_900_000_000, 0).UTC()}
	copy(s.p.TrustedKey[:], priv.Public().(ed25519.PublicKey))
	scope, ok := s.p.ScopeID()
	if !ok {
		t.Fatal("could not bind fixture scope")
	}
	old, _, _ := sampleImage(t, strings.Repeat("ab", 20), "linux", "amd64", runtimeEnv+"=gateway")
	s.installed = Installed{Version: "1.9.2", Image: old, Schema: 16}
	first := Release{Version: s.installed.Version, Image: old, FromMin: 15, FromMax: 16, TargetSchema: 16}
	start := Metadata{Format: format, Channel: channel, Platform: platform, Repository: s.p.Repository,
		Sequence: 40, PublishedAt: s.at.Unix() - 750, ExpiresAt: s.at.Unix() + 750, Release: first}
	s.floor = Checkpoint{Scope: scope, SubjectSHA: sha256.Sum256(jsonBytes(t, start)),
		Sequence: start.Sequence, PublishedAt: start.PublishedAt, Release: start.Release}
	within, currentManifest, currentConfig := sampleImage(t, strings.Repeat("cd", 20), "linux", "amd64", runtimeEnv+"=gateway")
	s.manifest, s.config = currentManifest, currentConfig
	s.m = Metadata{Format: format, Channel: channel, Platform: platform, Repository: s.p.Repository,
		Sequence: 41, PublishedAt: s.at.Unix() - 600, ExpiresAt: s.at.Unix() + 600,
		Release: Release{Version: "1.10.0", Image: within, FromMin: 16, FromMax: 17, TargetSchema: 18}}
	return s
}

func (s sample) sign(w []byte) []byte {
	return ed25519.Sign(s.signer, append([]byte(signatureDomain), w...))
}

func (s sample) check(t *testing.T, want State) Checkpoint {
	t.Helper()
	w := jsonBytes(t, s.m)
	r, c := Check(s.p, s.installed, s.floor, s.at, w, s.sign(w), s.manifest, s.config)
	assertResult(t, want, r, c)
	return c
}

func assertResult(t *testing.T, want State, got Result, advanced Checkpoint) {
	t.Helper()
	if got.State != want {
		t.Fatalf("got %s, want %s", got.State, want)
	}
	success := want == Available || want == Current || want == Incompatible
	if success != (got.CandidateVersion != "" && advanced != (Checkpoint{})) ||
		(!success && (got.CandidateVersion != "" || advanced != (Checkpoint{}))) {
		t.Fatal("unverified state disclosed a candidate or returned an acceptance floor")
	}
}

func TestSignedAvailabilityAndSameSequenceMustBeExact(t *testing.T) {
	s := makeSample(t)
	next := s.check(t, Available)
	s.floor = next
	if again := s.check(t, Available); again != next {
		t.Fatal("identical verified check changed its catalog floor")
	}
	s.m.ExpiresAt++
	s.check(t, Downgrade)
	s.m.Sequence++ // a new revision may renew lifetime, never mutate release facts
	s.check(t, Available)
	s.m.Release.FromMin--
	s.check(t, Downgrade)
}

func TestInstalledCurrentAndCompatibility(t *testing.T) {
	s := makeSample(t)
	next := s.check(t, Available)
	s.floor = next
	s.installed = Installed{Version: next.Release.Version, Image: next.Release.Image, Schema: next.Release.TargetSchema}
	s.check(t, Current)
	s.installed.Schema--
	s.check(t, Incompatible) // current digest but migration not finished is not "current"
	s = makeSample(t)
	s.installed.Schema = s.m.Release.FromMax + 1
	newFloor := s.check(t, Incompatible)
	if newFloor.Sequence != s.m.Sequence {
		t.Fatal("incompatible but verified state did not request monotone persistence")
	}
	s.floor = newFloor
	s.m.Sequence--
	s.check(t, Downgrade)
}

func TestRejectSignatureSchemaAndTrustScopeFailures(t *testing.T) {
	t.Run("unsigned and wrong domain", func(t *testing.T) {
		s := makeSample(t)
		w := jsonBytes(t, s.m)
		for _, sig := range [][]byte{nil, ed25519.Sign(s.signer, w), ed25519.Sign(ed25519.NewKeyFromSeed(make([]byte, 32)), append([]byte(signatureDomain), w...))} {
			r, c := Check(s.p, s.installed, s.floor, s.at, w, sig, s.manifest, s.config)
			assertResult(t, Unverified, r, c)
		}
	})
	t.Run("exact representation", func(t *testing.T) {
		s := makeSample(t)
		w := jsonBytes(t, s.m)
		for _, raw := range [][]byte{
			append([]byte(" "), w...),
			append([]byte(`{"sequence":1,`), w[1:]...),
			append(append([]byte{}, w...), []byte(`{}`)...),
			append([]byte(`{"unknown":"not retained",`), w[1:]...),
			make([]byte, maxMetadata+1),
		} {
			r, c := Check(s.p, s.installed, s.floor, s.at, raw, s.sign(raw), s.manifest, s.config)
			assertResult(t, Unverified, r, c)
		}
	})
	for _, row := range []struct {
		name   string
		change func(*sample)
		want   State
	}{
		{"uncommissioned floor", func(s *sample) { s.floor = Checkpoint{} }, Unavailable},
		{"foreign scope floor", func(s *sample) { s.floor.Scope[0] ^= 1 }, Unavailable},
		{"unknown installed build", func(s *sample) { s.installed.Image.BuildID = "dirty" }, Unavailable},
		{"unknown installed version", func(s *sample) { s.installed.Version = "dev-unknown-version" }, Unavailable},
		{"installed tag mismatch", func(s *sample) { s.installed.Image.BuildID = s.m.Release.Image.BuildID }, Unavailable},
		{"unsafe repository", func(s *sample) { s.p.Repository = "https://fixture-org.invalid/huetix" }, Unavailable},
		{"empty trust root", func(s *sample) { s.p.TrustedKey = [32]byte{} }, Unavailable},
		{"clock missing", func(s *sample) { s.at = time.Time{} }, Unavailable},
		{"foreign signed namespace", func(s *sample) { s.m.Repository = "ghcr.io/other-owner/huetix" }, Unverified},
		{"foreign signed platform", func(s *sample) { s.m.Platform = "linux/arm64" }, Unverified},
		{"release range schema downgrade", func(s *sample) { s.m.Release.TargetSchema = 15 }, Unverified},
		{"not stable release channel", func(s *sample) { s.m.Channel = "preview" }, Unverified},
		{"not stable release version", func(s *sample) { s.m.Release.Version = "1.10.1-rc.1" }, Unverified},
	} {
		t.Run(row.name, func(t *testing.T) { s := makeSample(t); row.change(&s); s.check(t, row.want) })
	}
}

func TestRejectExpiredTimeRewindAndLowerVersion(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*sample)
		want   State
	}{
		{"expiry boundary", func(s *sample) { s.m.ExpiresAt = s.at.Unix() }, Stale},
		{"future timestamp", func(s *sample) { s.m.PublishedAt = s.at.Unix() + 1 }, Stale},
		{"long lived", func(s *sample) { s.m.ExpiresAt = s.m.PublishedAt + maxValiditySeconds + 1 }, Stale},
		{"clock rewind", func(s *sample) { s.at = time.Unix(s.floor.PublishedAt-1, 0) }, Unavailable},
		{"publisher time rewind", func(s *sample) { s.m.PublishedAt = s.floor.PublishedAt - 1 }, Downgrade},
		{"signed lower sequence", func(s *sample) { s.m.Sequence = s.floor.Sequence - 1 }, Downgrade},
		{"signed lower version", func(s *sample) { s.m.Release.Version = "1.9.1"; s.m.Sequence += 50 }, Downgrade},
		{"same version different image", func(s *sample) { s.m.Release.Version = s.installed.Version }, Downgrade},
		{"leading zero segment", func(s *sample) { s.m.Release.Version = "1.010.0" }, Unverified},
	} {
		t.Run(row.name, func(t *testing.T) { s := makeSample(t); row.change(&s); s.check(t, row.want) })
	}
}

func TestOCIConfigAndActualArtifactBinding(t *testing.T) {
	t.Run("swap actual content", func(t *testing.T) {
		s := makeSample(t)
		s.manifest = append(append([]byte{}, s.manifest...), '\n')
		s.check(t, ArtifactMismatch)
		s = makeSample(t)
		s.config = append(append([]byte{}, s.config...), '\n')
		s.check(t, ArtifactMismatch)
	})
	t.Run("signer references mismatched artifact", func(t *testing.T) {
		s := makeSample(t)
		// A valid release signature alone is still not evidence for an OCI
		// signed build identity different from its bound revision label.
		s.m.Release.Image.BuildID = strings.Repeat("12", 20)
		s.check(t, ArtifactMismatch)
		s = makeSample(t)
		s.m.Release.Image, s.manifest, s.config = sampleImage(t, s.m.Release.Image.BuildID, "linux", "arm64", runtimeEnv+"=gateway")
		s.check(t, ArtifactMismatch)
		s = makeSample(t)
		s.m.Release.Image, s.manifest, s.config = sampleImage(t, s.m.Release.Image.BuildID, "linux", "amd64", runtimeEnv+"=staging-ui")
		s.check(t, ArtifactMismatch)
	})
	t.Run("wrong config link and duplicate", func(t *testing.T) {
		s := makeSample(t)
		wrong := strings.Replace(string(s.manifest), s.m.Release.Image.ConfigDigest, contentDigest([]byte("other config")), 1)
		s.manifest = []byte(wrong)
		s.m.Release.Image.ManifestDigest = contentDigest(s.manifest)
		s.check(t, ArtifactMismatch)
		s = makeSample(t)
		s.config = append([]byte(`{"Config":null,`), s.config[1:]...)
		s.m.Release.Image, s.manifest = manifestForConfig(t, s.m.Release.Image.BuildID, s.config)
		s.check(t, ArtifactMismatch)
	})
	t.Run("verified view never discloses repository, SHA or manifest", func(t *testing.T) {
		s := makeSample(t)
		raw := jsonBytes(t, s.m)
		r, _ := Check(s.p, s.installed, s.floor, s.at, raw, s.sign(raw), s.manifest, s.config)
		want := `{"state":"available","installed_version":"1.9.2","candidate_version":"1.10.0"}`
		if string(jsonBytes(t, r)) != want {
			t.Fatal("non-allowlisted cabinet projection")
		}
	})
}

func TestSignedReleaseHistoryAndPinnedRegistry(t *testing.T) {
	s := makeSample(t)
	s.m.Repository = "registry.example.org/open/huetix"
	s.p.Repository = s.m.Repository
	s.floor.Scope, _ = s.p.ScopeID()
	s.m.History = []Change{{s.m.Release.Version, "Проверка версии"}, {s.installed.Version, "Previous release"}}
	s.check(t, Available)
	for _, bad := range []string{"host/name", "user@host.org/huetix", "host.org/path:latest", "host.org/-name", "host.org/name;echo", "https://host.org/name", "host.org//name"} {
		p := s.p
		p.Repository = bad
		if _, ok := p.ScopeID(); ok {
			t.Fatal("unqualified repository admitted")
		}
	}
	for _, bad := range []Change{{"1.11.0", "newer"}, {"1.10.0", "equal"}, {"01.0.0", "wrong"}, {"1.9.0", "<tag>"}, {"1.9.0", "a\nb"}, {"1.9.0", "aa\u202ebb"}, {"1.9.0", strings.Repeat("x", 401)}} {
		s.m.History[1] = bad
		s.check(t, Unverified)
	}
	s.m.History = []Change{{s.installed.Version, "Wrong first version"}}
	s.check(t, Unverified)
}
