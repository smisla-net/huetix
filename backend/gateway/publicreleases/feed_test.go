package publicreleases

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

const validRelease = `{"name":"Huetix 0.0.1","tag_name":"v0.0.1","draft":false,"prerelease":true,
"published_at":"2026-12-23T07:45:10Z","target_commitish":"1234567890123456789012345678901234567890",
"html_url":"https://elsewhere.example","body":"discard this"}`

func response(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)),
	}
}

func TestCanonicalRepository(t *testing.T) {
	const repo = "https://api.github.com/repos/smisla-net/huetix/"
	if endpoint != repo+"releases" || tagsEndpoint != repo+"tags?per_page=100" {
		t.Fatal("expected releases and tags from the Huetix repository")
	}
}

func TestPublicReleaseFeedCacheAndRecovery(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	f := New()
	f.now = func() time.Time { return now }
	calls := 0
	f.client.Transport = transportFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == tagsEndpoint {
			if req.Method != http.MethodGet || req.Body != nil || req.Header.Get("If-None-Match") != "" || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
				t.Error("unexpected tag request")
			}
			if calls == 2 {
				return response(http.StatusOK, "[]"), nil
			}
			return response(http.StatusOK, `[{"name":"v0.0.1","commit":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}]`), nil
		}
		calls++
		if req.URL.String() != endpoint || req.Method != http.MethodGet || req.Body != nil ||
			req.Header.Get("User-Agent") != "Huetix" || req.Header.Get("Accept") != "application/vnd.github+json" ||
			req.Header.Get("Cookie") != "" || req.Header.Get("Authorization") != "" ||
			(req.Header.Get("If-None-Match") == `W/"one"`) != (calls >= 2) {
			t.Errorf("unexpected upstream request: %s %s %v", req.Method, req.URL, req.Header)
		}
		switch calls {
		case 1:
			legacy := strings.ReplaceAll(validRelease, "Huetix 0.0.1", "BEpusdt v2.1.0")
			res := response(http.StatusOK, "["+legacy+","+validRelease+"]")
			res.Header.Set("ETag", `W/"one"`)
			return res, nil
		case 2:
			return response(http.StatusNotModified, ""), nil
		case 3:
			res := response(http.StatusTooManyRequests, "{}")
			res.Header.Set("Retry-After", "1800")
			return res, nil
		case 4:
			return response(http.StatusOK, "null"), nil
		case 5:
			return nil, errors.New("offline")
		default:
			return response(http.StatusOK, "[]"), nil
		}
	})
	if s := f.Cached(); s.State != "pending" || s.SyncedAt != 0 || s.Releases == nil {
		t.Fatalf("initial snapshot: %+v", s)
	}
	s := f.Refresh(ctx)
	if s.State != "current" || s.SyncedAt != now.Unix() || len(s.Releases) != 1 ||
		s.Releases[0].Tag != "v0.0.1" || !s.Releases[0].Prerelease || s.Releases[0].CommitSHA != strings.Repeat("a", 40) {
		t.Fatalf("first publication: %+v", s)
	}
	s.Releases[0].Tag = "mutated"
	if s = f.Refresh(ctx); calls != 1 || s.Releases[0].Tag != "v0.0.1" {
		t.Fatalf("throttled cached copy: %d %+v", calls, s)
	}
	now = now.Add(minGap)
	if s = f.Refresh(ctx); calls != 2 || s.SyncedAt != now.Unix() || len(s.Releases) != 1 || s.Releases[0].CommitSHA != "" {
		t.Fatalf("304 did not confirm cache: %d %+v", calls, s)
	}
	lastSuccess := s.SyncedAt
	now = now.Add(minGap)
	if s = f.Refresh(ctx); calls != 3 || s.State != "unavailable" || s.SyncedAt != lastSuccess || len(s.Releases) != 1 {
		t.Fatalf("429 lost cache: %d %+v", calls, s)
	}
	now = now.Add(29 * time.Minute)
	if s = f.Refresh(ctx); calls != 3 || s.State != "unavailable" {
		t.Fatalf("Retry-After skipped: %d %+v", calls, s)
	}
	now = now.Add(time.Minute)
	for _, wantCalls := range []int{4, 5} {
		if s = f.Refresh(ctx); calls != wantCalls || s.State != "unavailable" || s.SyncedAt != lastSuccess || len(s.Releases) != 1 {
			t.Fatalf("malformed/offline fetch lost cache: %d %+v", calls, s)
		}
		now = now.Add(minGap)
	}
	if s = f.Refresh(ctx); calls != 6 || s.State != "current" || s.SyncedAt != now.Unix() || s.Releases == nil || len(s.Releases) != 0 {
		t.Fatalf("empty feed did not clear the old listing: %d %+v", calls, s)
	}
}

func TestPublicReleaseFeedRedirectAndUnexpected304(t *testing.T) {
	f := New()
	calls := 0
	f.client.Transport = transportFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		res := response(http.StatusFound, "")
		res.Header.Set("Location", "https://elsewhere.example")
		return res, nil
	})
	if s := f.Refresh(context.Background()); calls != 1 || s.State != "unavailable" || s.SyncedAt != 0 {
		t.Fatalf("redirect accepted: %d %+v", calls, s)
	}
	f = New()
	f.client.Transport = transportFunc(func(req *http.Request) (*http.Response, error) {
		return response(http.StatusNotModified, ""), nil
	})
	if s := f.Refresh(context.Background()); s.State != "unavailable" || s.SyncedAt != 0 {
		t.Fatalf("accepted unexpected 304: %+v", s)
	}
}

func TestPublicReleaseFeedConcurrentRefresh(t *testing.T) {
	f := New()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	begin, finish := make(chan struct{}), make(chan struct{})
	f.client.Transport = transportFunc(func(req *http.Request) (*http.Response, error) {
		close(begin) // a second outbound call is a failure
		select {
		case <-finish:
			return response(http.StatusOK, "[]"), nil
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
	})
	var wg sync.WaitGroup
	refresh := func() {
		if s := f.Refresh(ctx); s.State != "current" {
			t.Errorf("expected concurrent refresh result: %+v", s)
		}
	}
	wg.Go(refresh)
	select {
	case <-begin:
	case <-ctx.Done():
		t.Fatal("request did not start")
	}
	wg.Go(refresh)
	if s := f.Cached(); s.State != "pending" || s.SyncedAt != 0 {
		t.Errorf("cached read waited on refresh or invented sync: %+v", s)
	}
	close(finish)
	wg.Wait()
}

func TestPublicReleaseFeedBounds(t *testing.T) {
	for _, body := range []string{
		"null", "{}", `[null]`, `["a"]`, `[{"name":"Huetix","tag_name":"v0.0.1"}]`,
		"[" + validRelease + "," + validRelease + "]", "[" + strings.Repeat(validRelease+",", pageSize) + validRelease + "]",
		"[" + strings.Replace(validRelease, `"prerelease":true`, `"prerelease":"true"`, 1) + "]",
		"[" + strings.Replace(validRelease, `"published_at":"2026-12-23T07:45:10Z"`, `"published_at":null`, 1) + "]",
	} {
		if r, ok := parse([]byte(body)); ok || r != nil {
			t.Fatal("accepted invalid release data")
		}
	}
	f := New()
	f.client.Transport = transportFunc(func(req *http.Request) (*http.Response, error) {
		return response(http.StatusOK, "[]"+strings.Repeat(" ", maxBody)), nil
	})
	if s := f.Refresh(context.Background()); s.State != "unavailable" || s.SyncedAt != 0 {
		t.Fatalf("accepted an oversized payload: %+v", s)
	}
}

func TestPublicReleaseLinkNeedsUnambiguousPublicTag(t *testing.T) {
	tag := `{"name":"v0.0.1","commit":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}`
	for _, body := range []string{"null", "{}", "[]", "[" + tag + "," + tag + "]", strings.ReplaceAll("["+tag+"]", strings.Repeat("a", 40), strings.Repeat("0", 40)), `[{"name":"v0.0.1","commit":{"sha":"main"}}]`} {
		if tagCommits([]byte(body))["v0.0.1"] != "" {
			t.Fatal("invalid public tag authorized a link")
		}
	}
	r, ok := parse([]byte("[" + validRelease + "]"))
	if !ok || len(r) != 1 || r[0].CommitSHA != "" {
		t.Fatal("release target became a tag without verification")
	}
}
