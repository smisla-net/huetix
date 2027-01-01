//go:build linux

// Optional out-of-process deployer for one explicitly commissioned Docker
// Service. Never run in the gateway or expose its token to a browser.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/maintenance"
	"github.com/smisla-net/huetix/backend/gateway/releaseinfo"
	"github.com/smisla-net/huetix/backend/gateway/releaseinfo/localread"
)

const trusted = "/run/huetix-release/trusted"
const inbox = "/run/huetix-release/inbox"
const approved = "/run/huetix-approval"

var refused = errors.New("unverified deployment")
var sha = regexp.MustCompile("^[0-9a-f]{40}$")
var digest = regexp.MustCompile("^[0-9a-f]{64}$")
var uuid = regexp.MustCompile("^[a-zA-Z0-9_-]{4,80}$")

type runner struct {
	client                     *http.Client
	endpoint, id, token        string
	source, image, anchor, pin string
	current                    []byte
	dir                        string
	read                       func(context.Context) (localread.Offer, bool)
}

// The deployment operator chooses the repository independently of both
// profile.json and the signed feed. An unconfigured runner must stay inert.
func approvedTarget(repository, installedRepository, image string) bool {
	if !releaseinfo.ValidRepository(repository) || repository != installedRepository {
		return false
	}
	sum, ok := strings.CutPrefix(image, repository+"@sha256:")
	return ok && digest.MatchString(sum) && sum != strings.Repeat("0", 64)
}

func configure() (*runner, error) {
	base := os.Getenv("HUETIX_DEPLOY_API_ORIGIN")
	u, e := url.Parse(base)
	id := os.Getenv("HUETIX_DEPLOY_SERVICE_ID")
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || base != "https://"+u.Host || !uuid.MatchString(id) {
		return nil, refused
	}
	token, e := os.ReadFile("/run/huetix-operator/token")
	if e != nil || len(bytes.TrimSpace(token)) < 24 || len(token) > 4096 {
		return nil, refused
	}
	current, e := os.ReadFile("/run/huetix-operator/current.yaml")
	if e != nil || len(current) == 0 || len(current) > 1<<20 {
		return nil, refused
	}
	pin := os.Getenv("HUETIX_PROFILE_SHA256")
	profile, e := os.ReadFile(trusted + "/profile.json")
	sum := sha256.Sum256(profile)
	var p struct {
		Repository string `json:"repository"`
		Schema     uint32 `json:"installed_schema"`
		Image      struct {
			Build  string `json:"build_sha"`
			Digest string `json:"manifest_digest"`
		} `json:"installed_image"`
	}
	if e != nil || hex.EncodeToString(sum[:]) != pin || json.Unmarshal(profile, &p) != nil || p.Schema != 22 || !sha.MatchString(p.Image.Build) || !strings.HasPrefix(p.Image.Digest, "sha256:") || !digest.MatchString(p.Image.Digest[7:]) {
		return nil, refused
	}
	// This is a second, out-of-band operator pin for this upgrade. The signed
	// release feed and this pin must agree. A mutable tag is never accepted.
	image := os.Getenv("HUETIX_APPROVED_IMAGE")
	if !approvedTarget(os.Getenv("HUETIX_RELEASE_REPOSITORY"), p.Repository, image) {
		return nil, refused
	}
	installed, e := os.ReadFile("/run/huetix-install/installed")
	anchor := strings.TrimSuffix(string(installed), "\n")
	if e != nil || !regexp.MustCompile(`^[a-f0-9]{64} [1-9][0-9]* [a-f0-9]{40}$`).MatchString(anchor) {
		return nil, refused
	}
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{MaxResponseHeaderBytes: 32 * 1024}}
	r := &runner{client: client, endpoint: base + "/api/v1/services/" + id, id: id, token: string(bytes.TrimSpace(token)),
		source: p.Image.Build, image: p.Repository + "@" + p.Image.Digest, anchor: anchor, pin: image, current: current, dir: approved}
	r.read = func(ctx context.Context) (localread.Offer, bool) {
		return localread.ReadOffer(ctx, trusted, inbox, pin)
	}
	return r, nil
}

func (r *runner) call(ctx context.Context, method, tail string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, r.endpoint+tail, bytes.NewReader(body))
	if err != nil {
		return nil, refused
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	req.Header.Set("Accept", "application/json")
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, refused
	}
	defer resp.Body.Close()
	data, e := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if e != nil || len(data) >= 4<<20 || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, refused
	}
	return data, nil
}

func (r *runner) matches(ctx context.Context, expected []byte) bool {
	data, err := r.call(ctx, http.MethodGet, "", nil)
	var service struct {
		ID      string `json:"uuid"`
		Compose string `json:"docker_compose_raw"`
	}
	if err != nil || json.Unmarshal(data, &service) != nil || service.ID != r.id {
		return false
	}
	if bytes.Equal([]byte(service.Compose), expected) {
		return true
	}
	raw, e := base64.StdEncoding.DecodeString(service.Compose)
	return e == nil && bytes.Equal(raw, expected)
}

// Only replace the two exact pins inside the existing gateway section.
// PostgreSQL, migrations, roles, one-shot preparation and volumes are fixed.
func (r *runner) next(j maintenance.Schedule) ([]byte, bool) {
	if j.Source != r.source || !sha.MatchString(j.Target.Build) || j.Target.Build == r.source || j.Target.Image != r.pin {
		return nil, false
	}
	src := string(r.current)
	const marker = "\n  gateway:\n"
	if strings.Count(src, marker) != 1 {
		return nil, false
	}
	prefix, tail, _ := strings.Cut(src, marker)
	gate, volumes, ok := strings.Cut(tail, "\nvolumes:\n")
	oldImage := "    image: " + r.image + "\n"
	oldBuild := "      HUETIX_BUILD: " + r.source + "\n"
	if !ok || strings.Count(gate, oldImage) != 1 || strings.Count(gate, oldBuild) != 1 ||
		!strings.Contains(gate, ":/run/huetix-approval:ro\n") || !strings.Contains(gate, "      HUETIX_DEPLOYMENT_MODE: networks\n") {
		return nil, false
	}
	gate = strings.Replace(gate, oldImage, "    image: "+r.pin+"\n", 1)
	gate = strings.Replace(gate, oldBuild, "      HUETIX_BUILD: "+j.Target.Build+"\n", 1)
	return []byte(prefix + marker + gate + "\nvolumes:\n" + volumes), true
}
func (r *runner) admit(ctx context.Context, j maintenance.Schedule) bool {
	o, ok := r.read(ctx)
	return ok && o.Expires == j.Target.Expires && time.Now().Unix() < o.Expires && o.Build == j.Target.Build && o.Image == j.Target.Image && o.Image == r.pin && o.Version == j.Target.Version
}

func (r *runner) grant(build string) error {
	f, e := os.CreateTemp(r.dir, ".receipt-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.WriteString(r.anchor + " " + build + "\n"); e == nil {
		e = f.Sync()
	}
	if closeErr := f.Close(); e == nil {
		e = closeErr
	}
	if e != nil {
		return e
	}
	if e = os.Rename(f.Name(), filepath.Join(r.dir, build)); e != nil {
		return e
	}
	d, e := os.Open(r.dir)
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}
func (r *runner) execute(ctx context.Context, j maintenance.Schedule) string {
	next, ok := r.next(j)
	if !ok || !r.matches(ctx, r.current) || !r.admit(ctx, j) {
		return "blocked"
	}
	body, e := json.Marshal(map[string]string{"docker_compose_raw": base64.StdEncoding.EncodeToString(next)})
	if e != nil || r.grant(j.Target.Build) != nil {
		return "blocked"
	}
	if _, e = r.call(ctx, http.MethodPatch, "", body); e != nil || !r.matches(ctx, next) || !r.admit(ctx, j) {
		return "unknown"
	}
	if _, e = r.call(ctx, http.MethodPost, "/restart?latest=true", nil); e != nil {
		return "unknown"
	}
	return "sent"
}

func main() {
	r, err := configure()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Deployment runner not commissioned")
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	s := maintenance.Store{Dir: maintenance.Directory}
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		now := time.Now().Unix()
		if err = s.Heartbeat(now); err != nil {
			fmt.Fprintln(os.Stderr, "maintenance mailbox unavailable")
			os.Exit(1)
		}
		job, e := s.Claim(now, r.source, func(j maintenance.Schedule) bool { return r.admit(ctx, j) })
		if e == nil && job != nil {
			result := r.execute(ctx, *job)
			if s.Finish(job.ID, result) != nil {
				fmt.Fprintln(os.Stderr, "deployment status requires operator reconciliation")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
