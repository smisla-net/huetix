package owner

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/authsession"
	"github.com/smisla-net/huetix/backend/gateway/releaseinfo"
)

const (
	updateTestOrigin = "https://owner-update.example.test"
	updateTestDomain = "huetix/selfhost/release-metadata/v1\x00"
	updateTestMode   = "application/vnd.oci.image."
)

type updateTestRelease struct {
	policy    releaseinfo.Policy
	installed releaseinfo.Installed
	old       releaseinfo.Metadata
	current   releaseinfo.Metadata
	oldImage  UpdateStatusEvidence
	candidate UpdateStatusEvidence
	private   ed25519.PrivateKey
	now       time.Time
}

func updateJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func updateDigest(v []byte) string {
	x := sha256.Sum256(v)
	return "sha256:" + hex.EncodeToString(x[:])
}

func updateFixtureOCI(t *testing.T, rev string) (releaseinfo.Image, UpdateStatusEvidence) {
	t.Helper()
	c := updateJSON(t, map[string]any{
		"os": "linux", "architecture": "amd64",
		"rootfs": map[string]any{"type": "layers", "diff_ids": []string{updateDigest([]byte("synthetic diff"))}},
		"config": map[string]any{"User": "10001:10001", "Entrypoint": []string{"/usr/local/bin/huetix"},
			"Cmd": []string{"start"}, "Env": []string{"PATH=/usr/bin:/bin", "HUETIX_RUNTIME_MODE=gateway"},
			"Labels": map[string]string{"org.opencontainers.image.revision": rev}},
	})
	d := updateDigest(c)
	m := updateJSON(t, map[string]any{"schemaVersion": 2, "mediaType": updateTestMode + "manifest.v1+json",
		"layers": []any{map[string]any{"size": 93, "digest": updateDigest([]byte("synthetic layer")), "mediaType": updateTestMode + "layer.v1.tar+gzip"}},
		"config": map[string]any{"size": len(c), "digest": d, "mediaType": updateTestMode + "config.v1+json"}})
	return releaseinfo.Image{BuildID: rev, ManifestDigest: updateDigest(m), ConfigDigest: d}, UpdateStatusEvidence{Manifest: m, Config: c}
}

func updateFixture(t *testing.T) updateTestRelease {
	t.Helper()
	seed := sha256.Sum256([]byte("deterministic owner status test only"))
	s := updateTestRelease{private: ed25519.NewKeyFromSeed(seed[:]), now: time.Unix(1_900_000_000, 0).UTC()}
	s.policy.Repository = "ghcr.io/fixture-org/huetix-gateway"
	copy(s.policy.TrustedKey[:], s.private.Public().(ed25519.PublicKey))
	old, o := updateFixtureOCI(t, strings.Repeat("ab", 20))
	next, n := updateFixtureOCI(t, strings.Repeat("cd", 20))
	s.installed = releaseinfo.Installed{Version: "1.9.2", Image: old, Schema: 16}
	meta := func(sequence uint64, rel releaseinfo.Release) releaseinfo.Metadata {
		return releaseinfo.Metadata{Format: "huetix.selfhost.release.v1", Channel: "stable", Platform: "linux/amd64",
			Repository: s.policy.Repository, Sequence: sequence, PublishedAt: s.now.Unix() - 20, ExpiresAt: s.now.Unix() + 60, Release: rel}
	}
	s.old = meta(7, releaseinfo.Release{Version: "1.9.2", Image: old, FromMin: 16, FromMax: 16, TargetSchema: 16})
	s.current = meta(8, releaseinfo.Release{Version: "1.10.0", Image: next, FromMin: 16, FromMax: 16, TargetSchema: 16})
	s.oldImage, s.candidate = o, n
	return s
}

func (s updateTestRelease) evidence(t *testing.T, e UpdateStatusEvidence, m, floor releaseinfo.Metadata) UpdateStatusEvidence {
	t.Helper()
	e.Metadata = updateJSON(t, m)
	e.Signature = ed25519.Sign(s.private, append([]byte(updateTestDomain), e.Metadata...))
	scope, valid := s.policy.ScopeID()
	if !valid {
		t.Fatal("synthetic policy invalid")
	}
	e.Floor = releaseinfo.Checkpoint{Scope: scope, Sequence: floor.Sequence, PublishedAt: floor.PublishedAt,
		SubjectSHA: sha256.Sum256(updateJSON(t, floor)), Release: floor.Release}
	return e
}

func TestOwnerUpdateStatusSignedDurableReadOnly(t *testing.T) {
	s := updateFixture(t)
	clock := func() time.Time { return s.now }
	build := s.installed.Image.BuildID
	future := s.current
	future.Release.FromMin, future.Release.FromMax, future.Release.TargetSchema = 17, 18, 18
	cases := []struct {
		name      string
		evidence  UpdateStatusEvidence
		readOK    bool
		when      time.Time
		want      string
		candidate string
	}{
		{"verified unrecorded", s.evidence(t, s.candidate, s.current, s.old), true, s.now, updateStatusPending, ""},
		{"exact durable available", s.evidence(t, s.candidate, s.current, s.current), true, s.now, "available", "1.10.0"},
		{"durably current", s.evidence(t, s.oldImage, s.old, s.old), true, s.now, "current", ""},
		{"durably verified but incompatible schema", s.evidence(t, s.candidate, future, future), true, s.now, "incompatible", "1.10.0"},
		{"cannot prove stable local readback", s.evidence(t, s.candidate, s.current, s.current), false, s.now, "unavailable", ""},
		{"expired", s.evidence(t, s.candidate, s.current, s.current), true, s.now.Add(time.Minute), "stale", ""},
		{"rollback cannot be called current", s.evidence(t, s.oldImage, s.old, s.current), true, s.now, "downgrade_or_conflict", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			calls := 0
			type key struct{}
			ctx := context.WithValue(context.Background(), key{}, "checked-private-values-not-for-updates")
			cfg := UpdateStatusSelection{Policy: s.policy, Installed: s.installed, Readback: func(ctx context.Context, verify func(UpdateStatusEvidence)) bool {
				calls++
				if d, ok := ctx.Deadline(); !ok || time.Until(d) > updateStatusWait || ctx.Value(key{}) != nil {
					t.Fatal("readback received unbounded context or request data")
				}
				verify(c.evidence)
				return c.readOK
			}}
			got := updateStatusFor(ctx, build, func() time.Time { return c.when }, cfg)
			if got.State != c.want || got.CandidateVersion != c.candidate || got.BuildSHA != build || calls != 1 {
				t.Fatalf("wrong sanitized update verdict %#v (%d reads)", got, calls)
			}
			if got.State == "available" && got.InstalledVersion != "1.9.2" {
				t.Fatal("availability not tied to the installed profile")
			}
		})
	}

	e := s.evidence(t, s.candidate, s.current, s.current)
	perform := func(ev UpdateStatusEvidence) updateStatusData {
		return updateStatusFor(context.Background(), build, clock, UpdateStatusSelection{Policy: s.policy, Installed: s.installed,
			Readback: func(_ context.Context, verify func(UpdateStatusEvidence)) bool { verify(ev); return true }})
	}
	bad := e
	bad.Signature = append([]byte(nil), e.Signature...)
	bad.Signature[0] ^= 1
	if u := perform(bad); u.State != "unverified" || u.CandidateVersion != "" {
		t.Fatal("unverified signature exposed a candidate")
	}
	bad = e
	bad.Config = append([]byte(nil), e.Manifest...)
	if u := perform(bad); u.State != "artifact_mismatch" || u.CandidateVersion != "" {
		t.Fatal("wrong OCI config exposed a candidate")
	}
	refuse := UpdateStatusSelection{Policy: s.policy, Installed: s.installed,
		Readback: func(context.Context, func(UpdateStatusEvidence)) bool {
			t.Fatal("unbound binary reached readback")
			return true
		}}
	if u := updateStatusFor(context.Background(), strings.Repeat("ed", 20), clock, refuse); u.State != "unavailable" || u.InstalledVersion != "" {
		t.Fatal("mismatched clean build exposed operator metadata")
	}
	if u := updateStatusFor(context.Background(), build+"-dirty", clock, refuse); u.BuildSHA != "" || u.State != "unavailable" {
		t.Fatal("dirty source advertised itself as clean")
	}
	clockCalls := 0
	expiring := UpdateStatusSelection{Policy: s.policy, Installed: s.installed,
		Readback: func(_ context.Context, verify func(UpdateStatusEvidence)) bool { verify(e); return true }}
	expiredDuringReadback := updateStatusFor(context.Background(), build, func() time.Time {
		clockCalls++
		if clockCalls > 1 {
			return time.Unix(s.current.ExpiresAt, 0)
		}
		return s.now
	}, expiring)
	if expiredDuringReadback.State != "stale" || expiredDuringReadback.CandidateVersion != "" {
		t.Fatal("release expired before readback finished")
	}
	multi := UpdateStatusSelection{Policy: s.policy, Installed: s.installed,
		Readback: func(_ context.Context, verify func(UpdateStatusEvidence)) bool { verify(e); verify(e); return true }}
	if u := updateStatusFor(context.Background(), build, clock, multi); u.State != "unavailable" || u.CandidateVersion != "" {
		t.Fatal("a duplicate readback attained qualification")
	}
}

func TestOwnerUpdateStatusExactAuthorizedHTTPOnly(t *testing.T) {
	s := updateFixture(t)
	a := &Service{config: Config{Origin: updateTestOrigin, Username: "owner"}, host: "owner-update.example.test", sessions: authsession.New()}
	token, err := a.sessions.Mint("owner")
	if err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	calls, revoke := 0, false
	clockReads, expireAtResponse := 0, false
	clock := func() time.Time {
		clockReads++
		if expireAtResponse && clockReads >= 3 {
			return time.Unix(s.current.ExpiresAt, 0)
		}
		return s.now
	}
	e := s.evidence(t, s.candidate, s.current, s.current)
	a.mountUpdateStatus(r, &UpdateStatusSelection{Policy: s.policy, Installed: s.installed, Readback: func(_ context.Context, verify func(UpdateStatusEvidence)) bool {
		calls++
		verify(e)
		if revoke {
			a.sessions.Revoke(token)
		}
		return true
	}}, s.installed.Image.BuildID, clock)

	do := func(method, where, suffix string, cookie, csrf bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, where+OwnerUpdateStatusPath+suffix, nil)
		if cookie {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		}
		if csrf {
			req.Header.Add("X-Huetix-CSRF", a.csrf(token))
		}
		out := httptest.NewRecorder()
		r.ServeHTTP(out, req)
		return out
	}
	if w := do(http.MethodGet, updateTestOrigin, "", false, false); w.Code != http.StatusForbidden || calls != 0 {
		t.Fatal("anonymous request got owner update data")
	}
	if w := do(http.MethodGet, updateTestOrigin, "", true, false); w.Code != http.StatusForbidden || calls != 0 {
		t.Fatal("cookie-only request got owner update data")
	}
	if w := do(http.MethodGet, "https://pay.example.test", "", true, true); w.Code != http.StatusForbidden || calls != 0 {
		t.Fatal("buyer origin received owner update data")
	}
	if w := do(http.MethodGet, updateTestOrigin, "?floor=reset", true, true); w.Code != http.StatusBadRequest || calls != 0 {
		t.Fatal("request supplied trust input")
	}
	if w := do(http.MethodPost, updateTestOrigin, "", true, true); w.Code != http.StatusNotFound || calls != 0 {
		t.Fatal("read-only route registered a write")
	}
	w := do(http.MethodGet, updateTestOrigin, "", true, true)
	var out struct{ Data map[string]any }
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") ||
		json.Unmarshal(w.Body.Bytes(), &out) != nil || calls != 1 || len(out.Data) != 4 ||
		out.Data["update_state"] != "available" || out.Data["candidate_version"] != "1.10.0" ||
		out.Data["build_sha"] != s.installed.Image.BuildID || out.Data["installed_version"] != "1.9.2" {
		t.Fatalf("unexpected owner wire response %d, %d calls", w.Code, calls)
	}
	clockReads, expireAtResponse = 0, true
	w = do(http.MethodGet, updateTestOrigin, "", true, true)
	out.Data = nil
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || calls != 2 || clockReads != 3 ||
		len(out.Data) != 3 || out.Data["update_state"] != "stale" || out.Data["candidate_version"] != nil ||
		out.Data["build_sha"] != s.installed.Image.BuildID || out.Data["installed_version"] != "1.9.2" {
		t.Fatal("notice expiring at publication escaped or erased the admitted installed identity")
	}
	clockReads, expireAtResponse = 0, false
	revoke = true
	if w := do(http.MethodGet, updateTestOrigin, "", true, true); w.Code != http.StatusForbidden || calls != 3 ||
		clockReads != 2 || strings.Contains(w.Body.String(), "1.10.0") {
		t.Fatal("update observation escaped after owner session revoked")
	}
}

func TestOwnerUpdateStatusFeedOffNegotiation(t *testing.T) {
	s := updateFixture(t)
	a := &Service{config: Config{Origin: updateTestOrigin, Username: "owner"}, host: "owner-update.example.test", sessions: authsession.New()}
	token, err := a.sessions.Mint("owner")
	if err != nil {
		t.Fatal(err)
	}
	build := s.installed.Image.BuildID
	stock, configured := gin.New(), gin.New()
	a.mountUpdateStatus(stock, nil, build, func() time.Time { return s.now })
	// A configured but unavailable trusted reader is not equivalent to stock OFF.
	a.mountUpdateStatus(configured, &UpdateStatusSelection{Policy: s.policy, Installed: s.installed,
		Readback: func(context.Context, func(UpdateStatusEvidence)) bool { return false },
	}, build, func() time.Time { return s.now })
	for _, tc := range []struct {
		router *gin.Engine
		accept []string
		want   string
	}{
		{stock, nil, "unavailable"},
		{stock, []string{"application/json"}, "unavailable"},
		{stock, []string{updateStatusV2Accept}, updateFeedOff},
		{stock, []string{updateStatusV2Accept, "application/json"}, "unavailable"},
		{configured, []string{updateStatusV2Accept}, "unavailable"},
	} {
		req := httptest.NewRequest(http.MethodGet, updateTestOrigin+OwnerUpdateStatusPath, nil)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		req.Header.Set("X-Huetix-CSRF", a.csrf(token))
		for _, media := range tc.accept {
			req.Header.Add("Accept", media)
		}
		rr := httptest.NewRecorder()
		tc.router.ServeHTTP(rr, req)
		var wire struct {
			Data map[string]any
		}
		if rr.Code != http.StatusOK || rr.Header().Get("Cache-Control") != "no-store" ||
			rr.Header().Get("Vary") != "Accept" || json.Unmarshal(rr.Body.Bytes(), &wire) != nil ||
			len(wire.Data) != 2 || wire.Data["build_sha"] != build || wire.Data["update_state"] != tc.want {
			t.Fatal("legacy, feed-off or unavailable owner response changed")
		}
	}
	req := httptest.NewRequest(http.MethodGet, updateTestOrigin+OwnerUpdateStatusPath, nil)
	req.Header.Set("Accept", updateStatusV2Accept)
	rr := httptest.NewRecorder()
	stock.ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden || strings.Contains(rr.Body.String(), updateFeedOff) || strings.Contains(rr.Body.String(), build) {
		t.Fatal("negotiating does not authorize owner status")
	}
}

func TestOwnerUpdateStatusNegotiatedReleaseDetails(t *testing.T) {
	s := updateFixture(t)
	svc := &Service{config: Config{Origin: updateTestOrigin, Username: "owner"}, host: "owner-update.example.test", sessions: authsession.New()}
	token, err := svc.sessions.Mint("owner")
	if err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	var ev UpdateStatusEvidence
	svc.mountUpdateStatus(r, &UpdateStatusSelection{Policy: s.policy, Installed: s.installed, Readback: func(_ context.Context, f func(UpdateStatusEvidence)) bool { f(ev); return true }}, s.installed.Image.BuildID, func() time.Time { return s.now })
	get := func(accept string) updateStatusData {
		req := httptest.NewRequest("GET", updateTestOrigin+OwnerUpdateStatusPath, nil)
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		req.Header.Set("X-Huetix-CSRF", svc.csrf(token))
		req.Header.Set("Accept", accept)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var p struct{ Data updateStatusData }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &p) != nil {
			t.Fatal("owner view")
		}
		return p.Data
	}
	m := s.current
	m.History = []releaseinfo.Change{{Version: m.Release.Version, Summary: "Improved reports"}}
	ev = s.evidence(t, s.candidate, m, m)
	ev.SyncedAt = s.now.Unix()
	if get(updateStatusV2Accept).Release != nil || get("").Release != nil {
		t.Fatal("changed old client")
	}
	got := get(updateStatusV3Accept)
	if got.State != "available" || got.Release == nil || got.Release.Image != s.policy.Repository+"@"+m.Release.Image.ManifestDigest || len(got.Release.History) != 1 || got.Release.SyncedAt != ev.SyncedAt {
		t.Fatal("missing signed details")
	}
	now := s.now
	s.now = time.Unix(m.ExpiresAt, 0)
	if expired := get(updateStatusV3Accept); expired.State != "stale" || expired.Release != nil || expired.CandidateVersion != "" {
		t.Fatal("stale offer")
	}
	s.now = now
	m.Release.TargetSchema++
	ev = s.evidence(t, s.candidate, m, m)
	if g := get(updateStatusV3Accept); g.Release == nil || g.Release.Image != "" || g.State != "available" {
		t.Fatal("migration offered for quick switch")
	}
	m.Release.FromMin++
	m.Release.FromMax++
	ev = s.evidence(t, s.candidate, m, m)
	if g := get(updateStatusV3Accept); g.Release == nil || g.Release.Image != "" || g.State != "incompatible" {
		t.Fatal("incompatible offer")
	}
	ev.Signature[0] ^= 1
	if g := get(updateStatusV3Accept); g.Release != nil || g.State != "unverified" {
		t.Fatal("tampered details")
	}
}
