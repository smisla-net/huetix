package orderhttp

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

const guestCookie = "__Host-huetix-demo"

type guestAPI struct {
	h                *Handler
	db               *sql.DB
	origin, username string
	key              []byte
	showcase         *showcase
	prices           guestPrices
	usdPerUSDT       func() owner.MarketRate
}

// MountDemo is mounted on an independent host router with no admin, merchant,
// support or direct-link routes. Every POST requires the guest Origin and CSRF.
func (h *Handler) MountDemo(r *gin.Engine, origin, username string, key []byte, price demoPriceReader, usdPerUSDT func() owner.MarketRate) error {
	store, ok := h.config.Store.(*orderstore.Store)
	if !ok || store.DB == nil || h.buyerUI == nil || price == nil || len(key) < 32 || username == "" || origin == "" || origin == h.config.OwnerOrigin || origin == h.config.CheckoutOrigin {
		return errors.New("invalid demo profile")
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("huetix/demo/v1/" + origin))
	d := &guestAPI{h: h, db: store.DB, origin: origin, username: username, key: mac.Sum(nil),
		showcase: newShowcase(), usdPerUSDT: usdPerUSDT, prices: guestPrices{read: price, slots: make(chan struct{}, 1)}}
	g := r.Group("/api/demo", d.admit)
	g.GET("/session", d.session)
	g.POST("/session", d.enter)
	g.POST("/logout", d.requireGuest, d.logout)
	g.GET("/showcase", d.requireGuest, d.showcase.read)
	g.GET("/invoices", d.requireGuest, d.list)
	g.POST("/invoices", d.requireGuest, d.create)
	g.POST("/invoice-price", d.requireGuest, d.invoicePrice)
	return nil
}

func demoFail(c *gin.Context, status int, reason string) {
	c.AbortWithStatusJSON(status, gin.H{"error": reason})
}
func demoUnavailable(c *gin.Context) { demoFail(c, 503, "temporarily_unavailable") }
func (d *guestAPI) digest(label, value string) string {
	mac := hmac.New(sha256.New, d.key)
	mac.Write([]byte(label + "\x00" + value))
	return hex.EncodeToString(mac.Sum(nil))
}
func guestToken(r *http.Request) string {
	cookies := r.CookiesNamed(guestCookie)
	if len(cookies) != 1 || len(cookies[0].Value) != 64 {
		return ""
	}
	v := cookies[0].Value
	if _, err := hex.DecodeString(v); err != nil {
		return ""
	}
	return v
}
func issueCookie(c *gin.Context, age int) string {
	value := ""
	if age > 0 {
		var raw [32]byte
		rand.Read(raw[:])
		value = hex.EncodeToString(raw[:])
	}
	http.SetCookie(c.Writer, &http.Cookie{Name: guestCookie, Value: value, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: age})
	return value
}

func (d *guestAPI) admit(c *gin.Context) {
	privacy(c)
	r := c.Request
	c.Header("Cross-Origin-Resource-Policy", "same-origin")
	c.Header("X-Frame-Options", "DENY")
	if !d.h.admit(r, d.origin, false) || r.URL.IsAbs() || r.RequestURI != r.URL.Path || r.Header.Get("Authorization") != "" {
		c.AbortWithStatus(404)
		return
	}
	if r.Method == http.MethodPost {
		origin, csrf := headerValues(r.Header, "Origin"), headerValues(r.Header, "X-Demo-CSRF")
		token := guestToken(r)
		if len(origin) != 1 || origin[0] != d.origin || token == "" || len(csrf) != 1 || !hmac.Equal([]byte(csrf[0]), []byte(d.digest("csrf", token))) {
			demoFail(c, 403, "forbidden")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 18*time.Second)
	defer cancel()
	c.Request = r.WithContext(ctx)
	c.Next()
}

// Plain HTTP has already passed the configured TLS peer admission. Only use the
// rightmost address appended by that peer. Ignore client-supplied prefixes.
func (d *guestAPI) peer(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return ""
	}
	if f := r.Header.Values("X-Forwarded-For"); r.TLS == nil && len(f) > 0 {
		last := f[len(f)-1]
		host = strings.TrimSpace(last[strings.LastIndexByte(last, ',')+1:])
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || ip.Zone() != "" {
		return ""
	}
	ip = ip.Unmap()
	if ip.Is6() {
		ip = netip.PrefixFrom(ip, 64).Masked().Addr()
	}
	return d.digest("peer", ip.String())
}

func (d *guestAPI) active(r *http.Request) (bool, error) {
	token := guestToken(r)
	if token == "" {
		return false, nil
	}
	var active bool
	err := d.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT FROM huetix_coss.demo_sessions
 WHERE digest=$1 AND expires_at>clock_timestamp())`, d.digest("guest", token)).Scan(&active)
	return active, err
}

func (d *guestAPI) session(c *gin.Context) {
	active, err := d.active(c.Request)
	if err != nil {
		demoUnavailable(c)
		return
	}
	token := guestToken(c.Request)
	if !active {
		token = issueCookie(c, 600)
	}
	c.JSON(200, gin.H{"active": active, "csrf": d.digest("csrf", token)})
}
func (d *guestAPI) requireGuest(c *gin.Context) {
	active, err := d.active(c.Request)
	if err != nil {
		demoUnavailable(c)
		return
	}
	if !active {
		demoFail(c, 401, "expired")
		return
	}
	// A tab may still hold the previous guest after a second tab replaced
	// the cookie. Bind its reads to the original guest when supplied.
	if csrf := headerValues(c.Request.Header, "X-Demo-CSRF"); c.Request.Method == http.MethodGet && len(csrf) != 0 {
		if len(csrf) != 1 || !hmac.Equal([]byte(csrf[0]), []byte(d.digest("csrf", guestToken(c.Request)))) {
			demoFail(c, 403, "forbidden")
			return
		}
	}
	c.Next()
}

func (d *guestAPI) enter(c *gin.Context) {
	if _, ok := stringFields(c, 64); !ok {
		demoFail(c, 400, "invalid_request")
		return
	}
	peer := d.peer(c.Request)
	if peer == "" {
		demoFail(c, 403, "forbidden")
		return
	}
	ctx := c.Request.Context()
	active, err := d.active(c.Request)
	if err != nil {
		demoUnavailable(c)
		return
	}
	if active {
		d.session(c)
		return
	}
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		demoUnavailable(c)
		return
	}
	defer tx.Rollback()
	// Bound both the anonymous-to-active transition and the storage retained.
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(83102819)`); err != nil {
		demoUnavailable(c)
		return
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM huetix_coss.demo_sessions WHERE expires_at<=clock_timestamp()`); err != nil {
		demoUnavailable(c)
		return
	}
	var allowed bool
	if tx.QueryRowContext(ctx, `SELECT count(*)<2000 AND count(*) FILTER(WHERE peer=$1)<30 FROM huetix_coss.demo_sessions`, peer).Scan(&allowed) != nil {
		demoUnavailable(c)
		return
	}
	if !allowed {
		demoFail(c, 429, "limit")
		return
	}
	token := issueCookie(c, 3600)
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_coss.demo_sessions(digest,peer,expires_at) VALUES($1,$2,clock_timestamp()+interval '1 hour')`, d.digest("guest", token), peer); err != nil || tx.Commit() != nil {
		demoUnavailable(c)
		return
	}
	c.JSON(200, gin.H{"active": true, "csrf": d.digest("csrf", token)})
}
func (d *guestAPI) logout(c *gin.Context) {
	if _, ok := stringFields(c, 64); !ok {
		demoFail(c, 400, "invalid_request")
		return
	}
	if _, err := d.db.ExecContext(c.Request.Context(), `DELETE FROM huetix_coss.demo_sessions WHERE digest=$1`, d.digest("guest", guestToken(c.Request))); err != nil {
		demoUnavailable(c)
		return
	}
	issueCookie(c, -1)
	c.JSON(200, gin.H{})
}
