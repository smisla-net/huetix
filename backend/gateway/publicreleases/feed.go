package publicreleases

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	endpoint     = "https://api.github.com/repos/smisla-net/huetix/releases"
	tagsEndpoint = "https://api.github.com/repos/smisla-net/huetix/tags?per_page=100"
	pageSize     = 30
	maxBody      = 1 << 20
	timeout      = 5 * time.Second
	minGap       = 5 * time.Minute
	interval     = 24 * time.Hour
)

var (
	tagPattern = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)
	shaPattern = regexp.MustCompile(`^[a-f0-9]{40}$`)
	tagHeader  = regexp.MustCompile(`^(W/)?"[!#-~]{0,256}"$`)
)

type Release struct {
	Tag         string `json:"tag"`
	PublishedAt int64  `json:"published_at"`
	Prerelease  bool   `json:"prerelease"`
	CommitSHA   string `json:"commit_sha,omitempty"`
}

type Snapshot struct {
	State    string    `json:"state"`
	SyncedAt int64     `json:"synced_at,omitempty"`
	Releases []Release `json:"releases"`
}

// Feed is an installation-local, in-memory listing. It has no access to
// installed build identity, authentication, or the signed update channel.
type Feed struct {
	client *http.Client
	now    func() time.Time

	mu       sync.Mutex
	snapshot Snapshot
	etag     string
	next     time.Time
	inFlight chan struct{}
}

func New() *Feed {
	transport := &http.Transport{
		DialContext:        (&net.Dialer{Timeout: timeout}).DialContext,
		TLSClientConfig:    &tls.Config{MinVersion: tls.VersionTLS12},
		DisableCompression: true,
		DisableKeepAlives:  true,
	}
	return &Feed{
		client: &http.Client{
			Transport: transport,
			Timeout:   timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		now:      time.Now,
		snapshot: Snapshot{State: "pending", Releases: []Release{}},
	}
}

// Cached is also safe on a nil feed, which represents operator opt-out.
func (f *Feed) Cached() Snapshot {
	if f == nil {
		return Snapshot{State: "disabled", Releases: []Release{}}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.snapshot
	out.Releases = slices.Clone(out.Releases)
	return out
}

func (f *Feed) Run(ctx context.Context) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	f.Refresh(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			f.Refresh(ctx)
		}
	}
}

func (f *Feed) Refresh(ctx context.Context) Snapshot {
	if f == nil || ctx.Err() != nil {
		return f.Cached()
	}
	f.mu.Lock()
	if running := f.inFlight; running != nil {
		f.mu.Unlock()
		select {
		case <-running:
		case <-ctx.Done():
		}
		return f.Cached()
	}
	if f.now().Before(f.next) {
		f.mu.Unlock()
		return f.Cached()
	}
	done := make(chan struct{})
	f.inFlight = done
	etag := f.etag
	f.mu.Unlock()

	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result := f.fetch(requestCtx, endpoint, etag)
	var releases []Release
	if result.fresh {
		releases, result.fresh = parse(result.body)
	} else if result.unchanged {
		releases = f.Cached().Releases
	}
	if len(releases) > 0 {
		// A release can name a pre-existing tag. target_commitish is not evidence
		// of its commit. Resolve only public tags, never send the installed SHA.
		tags := f.fetch(requestCtx, tagsEndpoint, "")
		commits := tagCommits(tags.body)
		for i := range releases {
			releases[i].CommitSHA = commits[releases[i].Tag]
		}
		result.retry = tags.retry
	}

	f.mu.Lock()
	now := f.now()
	f.next = now.Add(minGap)
	if result.retry.After(f.next) {
		f.next = result.retry
	}
	switch {
	case result.fresh || result.unchanged:
		f.snapshot.State = "current"
		f.snapshot.SyncedAt = now.Unix()
		f.snapshot.Releases = releases
		if result.fresh {
			f.etag = result.etag
		} else if result.etag != "" {
			f.etag = result.etag
		}
	case ctx.Err() == nil:
		f.snapshot.State = "unavailable"
	}
	f.inFlight = nil
	close(done)
	f.mu.Unlock()
	return f.Cached()
}

type fetchResult struct {
	fresh     bool
	unchanged bool
	body      []byte
	etag      string
	retry     time.Time
}

func (f *Feed) fetch(ctx context.Context, url, etag string) fetchResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fetchResult{}
	}
	req.Header.Set("User-Agent", "Huetix")
	req.Header.Set("Accept", "application/vnd.github+json")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	res, err := f.client.Do(req)
	if err != nil {
		return fetchResult{}
	}
	defer res.Body.Close()

	nextTag := res.Header.Get("ETag")
	if !tagHeader.MatchString(nextTag) {
		nextTag = ""
	}
	switch res.StatusCode {
	case http.StatusNotModified:
		return fetchResult{unchanged: etag != "", etag: nextTag}
	case http.StatusOK:
		kind, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
		if err != nil || (kind != "application/json" && kind != "application/vnd.github+json") || res.ContentLength > maxBody {
			return fetchResult{}
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
		if err != nil || len(body) > maxBody {
			return fetchResult{}
		}
		return fetchResult{fresh: true, body: body, etag: nextTag}
	case http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return fetchResult{retry: retryAt(f.now(), res.Header)}
	default:
		return fetchResult{}
	}
}

func retryAt(now time.Time, header http.Header) time.Time {
	var until time.Time
	retry := header.Get("Retry-After")
	if seconds, err := strconv.ParseUint(retry, 10, 32); err == nil {
		until = now.Add(time.Duration(seconds) * time.Second)
	} else {
		until, _ = http.ParseTime(retry)
	}
	if header.Get("X-RateLimit-Remaining") == "0" {
		if unix, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			reset := time.Unix(unix, 0)
			if reset.After(until) {
				until = reset
			}
		}
	}
	return until
}

func parse(body []byte) ([]Release, bool) {
	// GitHub includes many metadata fields. Decode only the typed allowlist.
	var records []struct {
		Name        *string    `json:"name"`
		Tag         *string    `json:"tag_name"`
		Draft       *bool      `json:"draft"`
		Prerelease  *bool      `json:"prerelease"`
		PublishedAt *time.Time `json:"published_at"`
	}
	if json.Unmarshal(body, &records) != nil || records == nil || len(records) > pageSize {
		return nil, false
	}
	out := make([]Release, 0, len(records))
	seen := make(map[string]bool, len(records))
	for _, r := range records {
		if r.Draft == nil || r.Prerelease == nil || r.Tag == nil || *r.Tag == "" {
			return nil, false
		}
		if *r.Draft || r.Name == nil || (*r.Name != "Huetix" && !strings.HasPrefix(*r.Name, "Huetix ")) ||
			!tagPattern.MatchString(*r.Tag) {
			continue
		}
		if r.PublishedAt == nil || r.PublishedAt.Unix() <= 0 || seen[*r.Tag] {
			return nil, false
		}
		seen[*r.Tag] = true
		item := Release{Tag: *r.Tag, PublishedAt: r.PublishedAt.Unix(), Prerelease: *r.Prerelease}
		out = append(out, item)
	}
	return out, true
}

func tagCommits(body []byte) map[string]string {
	var tags []struct {
		Name   string `json:"name"`
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	if json.Unmarshal(body, &tags) != nil || len(tags) > 100 {
		return nil
	}
	out := make(map[string]string, len(tags))
	for _, t := range tags {
		if !tagPattern.MatchString(t.Name) {
			continue
		}
		if _, dup := out[t.Name]; dup || !shaPattern.MatchString(t.Commit.SHA) || t.Commit.SHA == strings.Repeat("0", 40) {
			return nil
		}
		out[t.Name] = t.Commit.SHA
	}
	return out
}
