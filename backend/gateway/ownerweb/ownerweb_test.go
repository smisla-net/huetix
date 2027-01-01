package ownerweb

import (
	"bytes"
	"compress/gzip"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gin-gonic/gin"
)

const (
	fixtureOrigin = "https://owner.example.test"
	fixtureHost   = "owner.example.test"
	fixtureJS     = "owner-cookie-x7_ABc9Z.js"
)

func ownerBundle() fstest.MapFS {
	return fstest.MapFS{
		"owner-cookie.html":             {Data: []byte(`<!doctype html>` + ownerMarker + `<script type="module" crossorigin src="` + assetsPrefix + fixtureJS + `"></script>`)},
		"assets/" + fixtureJS:           {Data: []byte("/* built owner cabinet */")},
		"assets/font-abc23489.ttf":      {Data: []byte("fixture font")},
		"assets/owner-cookie.js":        {Data: []byte("/* unhashed */")},
		"assets/inner/read-abc23489.js": {Data: []byte("/* nested */")},
		"assets/info-all1a2c3.html":     {Data: []byte("/* arbitrary html */")},
		"assets/owner-abc23489.js.map":  {Data: []byte("/* development source map */")},
	}
}

func mountFixture(t *testing.T, trustedProxy bool) *gin.Engine {
	t.Helper()
	engine := gin.New()
	if err := Mount(engine, fixtureOrigin, trustedProxy, ownerBundle()); err != nil {
		t.Fatal(err)
	}
	return engine
}

func TestOwnerCabinetRoutes(t *testing.T) {
	e := mountFixture(t, false)
	for _, tt := range []struct {
		method, target, host, origin string
		status                       int
		content                      string
	}{
		{http.MethodGet, "/login", fixtureHost, "", 200, "text/html"},
		{http.MethodGet, "/docs", fixtureHost, "", 302, "text/html"},
		{http.MethodGet, "/docs/", fixtureHost, "", 200, "text/html"},
		{http.MethodGet, "/docs/guide.css", fixtureHost, "", 200, "text/css"},
		{http.MethodHead, "/docs/guide.js", fixtureHost, "", 200, "text/javascript"},
		{http.MethodGet, "/docs/inter-latin-wght-normal.woff2", fixtureHost, "", 200, "font/woff2"},
		{http.MethodHead, "/docs/inter-cyrillic-wght-normal.woff2", fixtureHost, "", 200, "font/woff2"},
		{http.MethodGet, "/docs/OFL.txt", fixtureHost, "", 200, "text/plain"},
		{http.MethodGet, "/docs/mark.svg", fixtureHost, "", 200, "image/svg+xml"},
		{http.MethodGet, "/docs/", "checkout.example.test", "", 404, ""},
		{http.MethodGet, "/docs/guide.js", fixtureHost, "https://elsewhere.example.test", 404, ""},
		{http.MethodGet, "/docs/?ignored", fixtureHost, "", 404, ""},
		{http.MethodGet, "/docs/readme.md", fixtureHost, "", 404, ""},
		{http.MethodHead, "/login", fixtureHost, fixtureOrigin, 200, "text/html"},
		{http.MethodGet, assetsPrefix + fixtureJS, fixtureHost, "", 200, "text/javascript"},
		{http.MethodHead, assetsPrefix + fixtureJS, fixtureHost, "", 200, "text/javascript"},
		{http.MethodGet, assetsPrefix + "font-abc23489.ttf", fixtureHost, "", 200, "font/ttf"},
		{http.MethodGet, "/login", "checkout.example.test", "", 404, ""},
		{http.MethodGet, assetsPrefix + fixtureJS, "checkout.example.test", "", 404, ""},
		{http.MethodGet, "/login", fixtureHost, "https://elsewhere.example.test", 404, ""},
		{http.MethodGet, "/login?ignored", fixtureHost, "", 404, ""},
		{http.MethodGet, "/login?", fixtureHost, "", 404, ""},
		{http.MethodGet, assetsPrefix, fixtureHost, "", 404, ""},
		{http.MethodGet, assetsPrefix + "../owner-cookie.html", fixtureHost, "", 404, ""},
		{http.MethodGet, assetsPrefix + "%2E%2E/owner-cookie.html", fixtureHost, "", 404, ""},
		{http.MethodGet, assetsPrefix + "owner-cookie.js", fixtureHost, "", 404, ""},
		{http.MethodGet, assetsPrefix + "inner/read-abc23489.js", fixtureHost, "", 404, ""},
		{http.MethodGet, assetsPrefix + "info-all1a2c3.html", fixtureHost, "", 404, ""},
		{http.MethodGet, assetsPrefix + "owner-abc23489.js.map", fixtureHost, "", 404, ""},
		{http.MethodGet, "/secure/secure.html", fixtureHost, "", 404, ""},
	} {
		t.Run(tt.method+" "+tt.host+tt.target+" "+tt.origin, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.target, nil)
			r.Host, r.TLS = tt.host, &tls.ConnectionState{}
			r.Header.Set("Accept-Encoding", "gzip")
			if tt.origin != "" {
				r.Header.Set("Origin", tt.origin)
			}
			w := httptest.NewRecorder()
			e.ServeHTTP(w, r)
			if w.Code != tt.status {
				t.Fatalf("status %d, want %d", w.Code, tt.status)
			}
			if w.Header().Get("Content-Encoding") != "" {
				t.Fatal("ineligible owner route selected gzip")
			}
			if tt.status != 200 {
				if strings.Contains(w.Body.String(), ownerMarker) {
					t.Fatal("denied request got owner content")
				}
				return
			}
			if !strings.HasPrefix(w.Header().Get("Content-Type"), tt.content) ||
				w.Header().Get("X-Content-Type-Options") != "nosniff" ||
				!strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
				t.Fatalf("unexpected headers: %v", w.Header())
			}
			if tt.method == http.MethodHead {
				if w.Body.Len() != 0 || w.Header().Get("Content-Length") == "" {
					t.Fatalf("HEAD returned body or omitted length: %v %q", w.Header(), w.Body.String())
				}
			} else if w.Body.Len() == 0 {
				t.Fatal("empty built content")
			}
		})
	}
}

func TestOwnerCabinetRootRedirect(t *testing.T) {
	e := mountFixture(t, false)
	for _, tt := range []struct {
		method, target, host string
		tls                  *tls.ConnectionState
		status               int
	}{
		{http.MethodGet, "/", fixtureHost, &tls.ConnectionState{}, http.StatusFound},
		{http.MethodHead, "/", fixtureHost, &tls.ConnectionState{}, http.StatusFound},
		{http.MethodGet, "/", "checkout.example.test", &tls.ConnectionState{}, http.StatusNotFound},
		{http.MethodGet, "/", fixtureHost, nil, http.StatusNotFound},
		{http.MethodGet, "/?ignored", fixtureHost, &tls.ConnectionState{}, http.StatusNotFound},
	} {
		r := httptest.NewRequest(tt.method, tt.target, nil)
		r.Host, r.TLS = tt.host, tt.tls
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		location := w.Header().Get("Location")
		if w.Code != tt.status || location != "" && location != "/login" || (w.Code == 302) != (location == "/login") {
			t.Fatalf("%s %s %s: status %d, location %q", tt.method, tt.host, tt.target, w.Code, location)
		}
		if w.Code == http.StatusFound && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("redirect must not be cached")
		}
	}
}

func TestOwnerCabinetTrustedHTTPSForwarding(t *testing.T) {
	for _, tt := range []struct {
		proxy   bool
		header  []string
		success bool
	}{
		{true, []string{"https"}, true},
		{true, nil, false},
		{true, []string{"http"}, false},
		{true, []string{"https", "https"}, false},
		{true, []string{"https, http"}, false},
		{false, []string{"https"}, false},
	} {
		e := mountFixture(t, tt.proxy)
		r := httptest.NewRequest(http.MethodGet, "/login", nil)
		r.Host = fixtureHost
		for _, proto := range tt.header {
			r.Header.Add("X-Forwarded-Proto", proto)
		}
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		if (w.Code == 200) != tt.success {
			t.Fatalf("proxy=%t, %v: status %d", tt.proxy, tt.header, w.Code)
		}
	}
}

func TestOwnerCabinetRequiresCompiledEntry(t *testing.T) {
	bundle := ownerBundle()
	bundle["owner-cookie.html"].Data = []byte("<html>Wrong app</html>")
	if err := Mount(gin.New(), fixtureOrigin, false, bundle); err == nil {
		t.Fatal("accepted another entry")
	}
	bundle = ownerBundle()
	delete(bundle, "assets/"+fixtureJS)
	if err := Mount(gin.New(), fixtureOrigin, false, bundle); err == nil {
		t.Fatal("accepted a shell with a missing entry module")
	}
	if err := Mount(gin.New(), "http://"+fixtureHost, false, ownerBundle()); err == nil {
		t.Fatal("accepted insecure owner origin")
	}
}

func TestInvoiceOnlyMarkerKeepsDemoRoleIndependent(t *testing.T) {
	const marker = `<meta name="huetix-checkout" content="invoice-only">`
	for _, tt := range []struct {
		name, role  string
		invoiceOnly bool
	}{
		{name: "ordinary-owner"},
		{name: "retired-demo-owner", invoiceOnly: true},
		{name: "active-demo-owner", role: "owner", invoiceOnly: true},
		{name: "guest", role: "guest"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			router := gin.New()
			mount := MountProfile
			if tt.invoiceOnly {
				mount = MountInvoiceOnly
			}
			if err := mount(router, fixtureOrigin, false, ownerBundle(), tt.role); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodGet, "/login", nil)
			req.Host, req.TLS = fixtureHost, &tls.ConnectionState{}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			body := w.Body.String()
			if w.Code != http.StatusOK || strings.Contains(body, marker) != tt.invoiceOnly {
				t.Fatalf("incorrect invoice-only marker or shell status: %d", w.Code)
			}
			if got := strings.Contains(body, `name="huetix-demo"`); got != (tt.role != "") ||
				tt.role != "" && !strings.Contains(body, `name="huetix-demo" content="`+tt.role+`"`) {
				t.Fatal("incorrect demo role marker")
			}
		})
	}
}

func TestOwnerCabinetStaticGzip(t *testing.T) {
	const css = "owner-cookie-Abc23489.css"
	bundle := ownerBundle()
	bundle["assets/"+fixtureJS] = &fstest.MapFile{Data: bytes.Repeat([]byte("/* cabinet */"), 512)}
	bundle["assets/"+css] = &fstest.MapFile{Data: bytes.Repeat([]byte(".orders{display:block}"), 512)}
	for _, profile := range []string{"ordinary", "owner", "guest"} {
		t.Run(profile, func(t *testing.T) {
			engine := gin.New()
			var err error
			switch profile {
			case "ordinary":
				err = Mount(engine, fixtureOrigin, false, bundle)
			case "owner":
				err = MountInvoiceOnly(engine, fixtureOrigin, false, bundle, profile)
			case "guest":
				err = MountProfile(engine, fixtureOrigin, false, bundle, profile)
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range []struct{ name, mime string }{
				{fixtureJS, "text/javascript; charset=utf-8"},
				{css, "text/css; charset=utf-8"},
			} {
				t.Run(file.name, func(t *testing.T) {
					want := bundle["assets/"+file.name].Data
					get := func(method, encoding, origin, byteRange string) *httptest.ResponseRecorder {
						r := httptest.NewRequest(method, assetsPrefix+file.name, nil)
						r.Host, r.TLS = fixtureHost, &tls.ConnectionState{}
						r.Header.Set("Accept-Encoding", encoding)
						r.Header.Set("Origin", origin)
						if byteRange != "" {
							r.Header.Set("Range", byteRange)
						}
						w := httptest.NewRecorder()
						engine.ServeHTTP(w, r)
						return w
					}
					compressed := get(http.MethodGet, "br, GZip;q=0.8", fixtureOrigin, "")
					h := compressed.Header()
					if compressed.Code != 200 || h.Get("Content-Encoding") != "gzip" || compressed.Body.Len()*5 >= len(want)*2 ||
						h.Get("Content-Length") != strconv.Itoa(compressed.Body.Len()) ||
						h.Get("Content-Type") != file.mime ||
						h.Get("Cache-Control") != "public, max-age=31536000, immutable" ||
						h.Get("Cross-Origin-Resource-Policy") != "same-origin" ||
						h.Get("X-Content-Type-Options") != "nosniff" ||
						!strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") ||
						!slices.Contains(h.Values("Vary"), "Accept-Encoding") ||
						!slices.Contains(h.Values("Vary"), "Range") ||
						!slices.Contains(h.Values("Vary"), "Origin") {
						t.Fatalf("gzip response: %d %v", compressed.Code, h)
					}
					z, err := gzip.NewReader(compressed.Body)
					if err != nil {
						t.Fatal(err)
					}
					data, err := io.ReadAll(z)
					z.Close()
					if err != nil || !bytes.Equal(data, want) {
						t.Fatalf("gzip decoded to different content: %v", err)
					}
					head := get(http.MethodHead, "gzip", fixtureOrigin, "")
					if head.Code != 200 || head.Body.Len() != 0 ||
						!slices.Contains(head.Header().Values("Vary"), "Range") ||
						head.Header().Get("Content-Encoding") != "gzip" ||
						head.Header().Get("Content-Length") != h.Get("Content-Length") {
						t.Fatalf("HEAD: %d %v", head.Code, head.Header())
					}
					for _, encoding := range []string{"", "identity", "gzip;q=0, *;q=1", "gzip;q=1.001"} {
						plain := get(http.MethodGet, encoding, fixtureOrigin, "")
						if plain.Code != 200 || plain.Header().Get("Content-Encoding") != "" ||
							!slices.Contains(plain.Header().Values("Vary"), "Range") ||
							!slices.Contains(plain.Header().Values("Vary"), "Accept-Encoding") ||
							!bytes.Equal(plain.Body.Bytes(), want) {
							t.Fatalf("identity for %q: %d %v", encoding, plain.Code, plain.Header())
						}
					}
					partial := get(http.MethodGet, "gzip", fixtureOrigin, "bytes=0-7")
					if partial.Code != 206 || partial.Header().Get("Content-Encoding") != "" ||
						!slices.Contains(partial.Header().Values("Vary"), "Range") ||
						partial.Header().Get("Cache-Control") != "no-store" ||
						partial.Header().Get("Content-Range") != fmt.Sprintf("bytes 0-7/%d", len(want)) ||
						!bytes.Equal(partial.Body.Bytes(), want[:8]) {
						t.Fatalf("Range: %d %v", partial.Code, partial.Header())
					}
					denied := get(http.MethodGet, "gzip", "https://elsewhere.example.test", "")
					if denied.Code != 404 || denied.Header().Get("Content-Encoding") != "" || denied.Body.Len() != 0 {
						t.Fatalf("foreign origin: %d %v", denied.Code, denied.Header())
					}
				})
			}
		})
	}
}
