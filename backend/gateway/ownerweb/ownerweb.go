// Package ownerweb serves the compiled owner cabinet and offline product guide.
package ownerweb

import (
	"bytes"
	"embed"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/internal/staticgzip"
	"github.com/smisla-net/huetix/backend/paymentcontract"
)

const (
	assetsPrefix = "/owner-cookie-assets/assets/"
	// Maximum retained bytes for both representations per cabinet mount.
	ownerAssetGzipBudget = 8 << 20
	ownerMarker          = `<meta name="huetix-owner-profile" content="ordinary-owner-https-cookie-v1">`
)

// Vite's production asset names include a content hash. Only files from the
// built assets directory participate in this prefix.
var (
	moduleEntry = regexp.MustCompile(`<script type="module"[^>]* src="` + assetsPrefix + `([^"/]+\.js)"`)
	assetName   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*-[A-Za-z0-9_-]{8,}\.[A-Za-z0-9]+$`)
)

// The same public files can be hosted by any static web server.
//
//go:embed guide/index.html guide/guide.css guide/guide.js guide/mark.svg guide/*.woff2 guide/OFL.txt
var guide embed.FS

// Mount serves the owner shell and its assets. Enable trustProxyTLS only on
// a listener that admits the immediate forwarding peer before Gin and
// requires the TLS proxy to replace X-Forwarded-Proto.
func Mount(engine *gin.Engine, ownerOrigin string, trustProxyTLS bool, assets fs.FS) error {
	return MountProfile(engine, ownerOrigin, trustProxyTLS, assets, "")
}

// MountProfile injects the role only in the shell selected by the server.
// The marker controls presentation only. The guest host has its own router.
func MountProfile(engine *gin.Engine, ownerOrigin string, trustProxyTLS bool, assets fs.FS, profile string) error {
	return mountProfile(engine, ownerOrigin, trustProxyTLS, assets, profile, false)
}

// MountInvoiceOnly marks an owner shell whose checkout host serves issued invoices.
func MountInvoiceOnly(engine *gin.Engine, ownerOrigin string, trustProxyTLS bool, assets fs.FS, profile string) error {
	return mountProfile(engine, ownerOrigin, trustProxyTLS, assets, profile, true)
}

func mountProfile(engine *gin.Engine, ownerOrigin string, trustProxyTLS bool, assets fs.FS, profile string, invoiceOnly bool) error {
	origin, err := paymentcontract.AdmitTrustedCheckoutOrigin(ownerOrigin)
	if engine == nil || err != nil || origin.Base() != ownerOrigin || assets == nil {
		return errors.New("owner cabinet mount configuration invalid")
	}
	login, err := fs.ReadFile(assets, "owner-cookie.html")
	if err != nil || !bytes.Contains(login, []byte(ownerMarker)) {
		return errors.New("compiled owner cabinet entry missing or invalid")
	}
	if profile != "" {
		if profile != "owner" && profile != "guest" {
			return errors.New("invalid Workspace profile")
		}
		login = bytes.Replace(login, []byte(ownerMarker), []byte(ownerMarker+`<meta name="huetix-demo" content="`+profile+`">`), 1)
	}
	if invoiceOnly {
		login = bytes.Replace(login, []byte(ownerMarker), []byte(ownerMarker+`<meta name="huetix-checkout" content="invoice-only">`), 1)
	}
	entries, err := fs.ReadDir(assets, "assets")
	if err != nil {
		return errors.New("compiled owner cabinet assets missing")
	}
	type asset struct {
		contentType string
		data, gzip  []byte
	}
	files := make(map[string]asset, len(entries))
	remaining := ownerAssetGzipBudget
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !assetName.MatchString(entry.Name()) {
			continue
		}
		var file asset
		ext := strings.ToLower(path.Ext(entry.Name()))
		switch ext {
		case ".js", ".mjs":
			file.contentType = "text/javascript; charset=utf-8"
		case ".css":
			file.contentType = "text/css; charset=utf-8"
		case ".woff2":
			file.contentType = "font/woff2"
		case ".woff", ".png", ".svg", ".jpg", ".jpeg", ".webp", ".avif", ".ico":
			file.contentType = mime.TypeByExtension(ext)
		case ".ttf":
			file.contentType = "font/ttf"
		default:
			continue
		}
		if remaining > 0 && (ext == ".js" || ext == ".mjs" || ext == ".css") {
			data := readGzipCandidate(assets, "assets/"+entry.Name(), remaining)
			if compressed := staticgzip.Encode(data); len(compressed) != 0 && cap(data)+cap(compressed) <= remaining {
				file.data, file.gzip = data, compressed
				remaining -= cap(data) + cap(compressed)
			}
		}
		files[entry.Name()] = file
	}
	entry := moduleEntry.FindSubmatch(login)
	if len(entry) != 2 || files[string(entry[1])].contentType == "" {
		return errors.New("compiled owner cabinet module missing or invalid")
	}

	host := strings.TrimPrefix(ownerOrigin, "https://")
	serveLogin := func(c *gin.Context) {
		if !admitted(c.Request, ownerOrigin, host, trustProxyTLS) {
			c.Status(http.StatusNotFound)
			return
		}
		setHeaders(c.Writer.Header(), "no-store", "text/html; charset=utf-8")
		http.ServeContent(c.Writer, c.Request, "owner-cookie.html", time.Time{}, bytes.NewReader(login))
	}
	serveAsset := func(c *gin.Context) {
		name := strings.TrimPrefix(c.Request.URL.Path, assetsPrefix)
		file, ok := files[name]
		if len(file.gzip) != 0 {
			c.Writer.Header().Add("Vary", "Origin")
		}
		if !ok || !admitted(c.Request, ownerOrigin, host, trustProxyTLS) {
			c.Status(http.StatusNotFound)
			return
		}
		data := file.data
		if len(file.gzip) == 0 {
			var err error
			data, err = fs.ReadFile(assets, "assets/"+name)
			if err != nil {
				c.Status(http.StatusNotFound)
				return
			}
		}
		setHeaders(c.Writer.Header(), "public, max-age=31536000, immutable", file.contentType)
		staticgzip.Serve(c.Writer, c.Request, name, data, file.gzip)
	}
	redirectToLogin := func(c *gin.Context) {
		if !admitted(c.Request, ownerOrigin, host, trustProxyTLS) {
			c.Status(http.StatusNotFound)
			return
		}
		setHeaders(c.Writer.Header(), "no-store", "text/html; charset=utf-8")
		c.Redirect(http.StatusFound, "/login")
	}
	engine.GET("/", redirectToLogin)
	engine.HEAD("/", redirectToLogin)
	engine.GET("/login", serveLogin)
	engine.HEAD("/login", serveLogin)
	for filename, contentType := range map[string]string{
		"index.html":                       "text/html; charset=utf-8",
		"guide.css":                        "text/css; charset=utf-8",
		"guide.js":                         "text/javascript; charset=utf-8",
		"mark.svg":                         "image/svg+xml",
		"inter-latin-wght-normal.woff2":    "font/woff2",
		"inter-cyrillic-wght-normal.woff2": "font/woff2",
		"OFL.txt":                          "text/plain; charset=utf-8",
	} {
		data, err := guide.ReadFile("guide/" + filename)
		if err != nil || len(data) == 0 {
			return errors.New("embedded guide file unavailable")
		}
		servePage := func(c *gin.Context) {
			if !admitted(c.Request, ownerOrigin, host, trustProxyTLS) {
				c.Status(http.StatusNotFound)
				return
			}
			setHeaders(c.Writer.Header(), "no-cache", contentType)
			http.ServeContent(c.Writer, c.Request, filename, time.Time{}, bytes.NewReader(data))
		}
		route := "/docs/" + filename
		if filename == "index.html" {
			route = "/docs/"
		}
		engine.GET(route, servePage)
		engine.HEAD(route, servePage)
	}
	engine.GET("/docs", func(c *gin.Context) {
		if !admitted(c.Request, ownerOrigin, host, trustProxyTLS) {
			c.Status(http.StatusNotFound)
			return
		}
		setHeaders(c.Writer.Header(), "no-cache", "text/html; charset=utf-8")
		c.Redirect(http.StatusFound, "/docs/")
	})
	engine.GET(assetsPrefix+"*file", serveAsset)
	engine.HEAD(assetsPrefix+"*file", serveAsset)
	return nil
}

// Bound the work even if a supplied filesystem reports an incorrect size.
func readGzipCandidate(assets fs.FS, name string, budget int) []byte {
	file, err := assets.Open(name)
	if err != nil {
		return nil
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Size() > int64(budget) {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(budget)+1))
	if err != nil || len(data) > budget {
		return nil
	}
	return data
}

func admitted(r *http.Request, origin, host string, trustProxyTLS bool) bool {
	if r.Host != host || r.URL.IsAbs() || r.RequestURI != r.URL.Path ||
		r.URL.EscapedPath() != r.URL.Path || r.URL.Fragment != "" || r.URL.ForceQuery || r.URL.RawQuery != "" {
		return false
	}
	protos := r.Header.Values("X-Forwarded-Proto")
	if r.TLS == nil && !(trustProxyTLS && len(protos) == 1 && protos[0] == "https") {
		return false
	}
	origins := r.Header.Values("Origin")
	return len(origins) == 0 || (len(origins) == 1 && origins[0] == origin)
}

func setHeaders(h http.Header, cacheControl, contentType string) {
	h.Set("Content-Type", contentType)
	h.Set("Cache-Control", cacheControl)
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; font-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
}
