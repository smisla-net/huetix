package owner

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const workspaceAudienceSchema = `
CREATE TABLE huetix_coss.audience_installation (
 singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
 revision bigint NOT NULL CHECK (revision>0),
 enabled boolean NOT NULL,
 proxy text NOT NULL,
 header text NOT NULL);
CREATE TABLE huetix_coss.audience_projects (
 project_id text PRIMARY KEY REFERENCES huetix_m0.projects(id),
 revision bigint NOT NULL CHECK (revision>0),
 mode text NOT NULL CHECK (mode IN ('off','device','country','both')));
CREATE TABLE huetix_coss.audience_seen (
 project_id text NOT NULL REFERENCES huetix_m0.projects(id),
 trade_id text NOT NULL CHECK(trade_id ~ '^[A-Za-z0-9]{18}$'),
 first_at timestamptz NOT NULL,
 issued_week date NOT NULL,
 asset text NOT NULL CHECK(asset IN ('USDT','USDC','BNB','GRAM','TRX','ETH','BTC','LTC')),
 country text CHECK(country ~ '^([A-Z]{2}|unknown)$'),
 PRIMARY KEY(project_id, trade_id));
CREATE INDEX audience_seen_expiry ON huetix_coss.audience_seen(first_at);
CREATE INDEX audience_seen_cohort ON huetix_coss.audience_seen(project_id,issued_week,asset) WHERE country IS NOT NULL;
CREATE TABLE huetix_coss.audience_weekly (
 project_id text NOT NULL REFERENCES huetix_m0.projects(id),
 week date NOT NULL,
 dimension text NOT NULL CHECK(dimension IN ('country','device')),
 bucket text NOT NULL,
 views bigint NOT NULL CHECK(views BETWEEN 1 AND 1000000000),
 PRIMARY KEY(project_id,week,dimension,bucket));
CREATE TABLE huetix_coss.country_publications (
 project_id text NOT NULL REFERENCES huetix_m0.projects(id),
 week date NOT NULL,
 asset text NOT NULL CHECK(asset IN ('USDT','USDC','BNB','GRAM','TRX','ETH','BTC','LTC')),
 snapshot_at timestamptz NOT NULL,
 cells jsonb,
 PRIMARY KEY(project_id,week,asset));
GRANT SELECT,INSERT,UPDATE ON huetix_coss.audience_installation,huetix_coss.audience_projects TO huetix_runtime;
GRANT SELECT,INSERT,DELETE ON huetix_coss.audience_seen,huetix_coss.country_publications TO huetix_runtime;
GRANT SELECT,INSERT,UPDATE(views),DELETE ON huetix_coss.audience_weekly TO huetix_runtime;
`

type audiencePolicy struct {
	Revision int64  `json:"revision"`
	Enabled  bool   `json:"enabled"`
	Proxy    string `json:"proxy"`
	Header   string `json:"header"`
}

type audienceProjectPolicy struct {
	Revision int64  `json:"revision"`
	Mode     string `json:"mode"`
}

type workspaceAudience struct {
	owner   *Service
	proxies []netip.Prefix
}

type audienceReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readAudienceInstallation(ctx context.Context, read audienceReader, lock string) (audiencePolicy, error) {
	var p audiencePolicy
	err := read.QueryRowContext(ctx, `SELECT revision,enabled,proxy,header FROM huetix_coss.audience_installation WHERE singleton`+lock).
		Scan(&p.Revision, &p.Enabled, &p.Proxy, &p.Header)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return p, err
}

func readAudienceProject(ctx context.Context, read audienceReader, project, lock string) (audienceProjectPolicy, error) {
	p := audienceProjectPolicy{Mode: "off"}
	err := read.QueryRowContext(ctx, `SELECT revision,mode FROM huetix_coss.audience_projects WHERE project_id=$1`+lock, project).
		Scan(&p.Revision, &p.Mode)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return p, err
}

func (s *Service) MountWorkspaceCheckoutReporting(r *gin.Engine, proxies []netip.Prefix, defaultAudience, defaultCountry bool) {
	a := &workspaceAudience{s, append([]netip.Prefix(nil), proxies...)}
	base := r.Group("/api/admin/workspace", noStore, noQuery, s.RequireOwner)
	base.GET("/audience-policy", a.installation)
	base.POST("/audience-policy", a.installation)
	base.GET("/projects/:project_id/audience-policy", a.project)
	base.POST("/projects/:project_id/audience-policy", a.project)
	if defaultAudience {
		r.GET("/api/admin/projects/:project_id/checkout-analytics/audience", noStore, s.RequireOwner, a.readAudience)
	}
	if defaultCountry {
		r.GET(checkoutCountryAnalyticsV1Path, noStore, s.RequireOwner, a.readCountry)
	}
	buyer := r.Group("/api/portal/checkout/:trade", noStore, noQuery)
	buyer.GET("/audience", a.consentTicket)
	buyer.POST("/audience", a.firstDisplay)
}

const audienceLock = " FOR UPDATE"
const audienceShare = " FOR SHARE"

func (a *workspaceAudience) validProxy(p audiencePolicy) bool {
	if p.Proxy == "" {
		return p.Header == ""
	}
	if p.Header != "CF-IPCountry" && p.Header != "X-Huetix-Country" {
		return false
	}
	addr, err := netip.ParseAddr(p.Proxy)
	if err != nil || addr.Zone() != "" || addr.Unmap().String() != p.Proxy || addr.IsUnspecified() || addr.IsMulticast() {
		return false
	}
	for _, prefix := range a.proxies {
		if prefix.IsValid() && prefix.Bits() > 0 && prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func (a *workspaceAudience) installation(c *gin.Context) {
	s := a.owner
	if !s.workspaceAccess(c) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()
	if c.Request.Method == http.MethodGet {
		p, err := readAudienceInstallation(ctx, s.db, "")
		if err != nil {
			unavailable(c)
			return
		}
		success(c, http.StatusOK, p)
		return
	}
	var req audiencePolicy
	if !decodeBounded(c, &req, 512) || req.Revision < 0 || !a.validProxy(req) {
		invalid(c)
		return
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	var created bool
	if err = tx.QueryRowContext(ctx, `WITH inserted AS (INSERT INTO huetix_coss.audience_installation(revision,enabled,proxy,header)
  VALUES(1,false,'','') ON CONFLICT DO NOTHING RETURNING 1) SELECT EXISTS(SELECT FROM inserted)`).Scan(&created); err != nil {
		unavailable(c)
		return
	}
	p, err := readAudienceInstallation(ctx, tx, audienceLock)
	if err != nil {
		unavailable(c)
		return
	}
	if req.Revision != p.Revision && (req.Revision != 0 || !created) {
		failure(c, http.StatusConflict, "conflict")
		return
	}
	if p.Enabled != req.Enabled || p.Proxy != req.Proxy || p.Header != req.Header {
		if _, err = tx.ExecContext(ctx, `UPDATE huetix_coss.audience_installation SET revision=revision+1,enabled=$1,proxy=$2,header=$3 WHERE singleton`, req.Enabled, req.Proxy, req.Header); err != nil {
			unavailable(c)
			return
		}
		if err = purgeWorkspaceAudience(ctx, tx, ""); err != nil {
			unavailable(c)
			return
		}
		req.Revision = p.Revision + 1
	} else {
		req = p
	}
	if _, ok := s.sessionWith(c.Request, true, tx); !ok {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	if tx.Commit() != nil {
		unavailable(c)
		return
	}
	success(c, http.StatusOK, req)
}

func purgeWorkspaceAudience(ctx context.Context, tx *sql.Tx, project string) error {
	for _, table := range []string{"audience_seen", "audience_weekly", "country_publications"} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM huetix_coss."+table+" WHERE $1='' OR project_id=$1", project); err != nil {
			return err
		}
	}
	return nil
}

func (a *workspaceAudience) project(c *gin.Context) {
	s := a.owner
	if !s.workspaceAccess(c) {
		return
	}
	project := c.Param("project_id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()
	if c.Request.Method == http.MethodGet {
		p, err := readAudienceProject(ctx, s.db, project, "")
		if err != nil {
			unavailable(c)
			return
		}
		success(c, http.StatusOK, p)
		return
	}
	var req struct {
		audienceProjectPolicy
		Clear bool `json:"clear"`
	}
	if !decodeBounded(c, &req, 256) || req.Revision < 0 || !validAudienceMode(req.Mode) {
		invalid(c)
		return
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	install, err := readAudienceInstallation(ctx, tx, audienceShare)
	if err != nil {
		unavailable(c)
		return
	}
	if !req.Clear && req.Mode != "off" && (!install.Enabled || (hasCountry(req.Mode) && (install.Proxy == "" || !a.validProxy(install)))) {
		invalid(c)
		return
	}
	var created bool
	if err = tx.QueryRowContext(ctx, `WITH inserted AS (INSERT INTO huetix_coss.audience_projects(project_id,revision,mode)
  SELECT id,1,'off' FROM huetix_m0.projects WHERE id=$1 AND owner_username=$2 ON CONFLICT DO NOTHING RETURNING 1)
  SELECT EXISTS(SELECT FROM inserted)`, project, s.config.Username).Scan(&created); err != nil {
		unavailable(c)
		return
	}
	p, err := readAudienceProject(ctx, tx, project, audienceLock)
	if err != nil {
		unavailable(c)
		return
	}
	if p.Revision == 0 || req.Revision != p.Revision && (req.Revision != 0 || !created) ||
		req.Clear && req.Mode != p.Mode {
		failure(c, http.StatusConflict, "conflict")
		return
	}
	if p.Mode != req.Mode || req.Clear {
		if _, err = tx.ExecContext(ctx, `UPDATE huetix_coss.audience_projects SET revision=revision+1,mode=$2 WHERE project_id=$1`, project, req.Mode); err != nil {
			unavailable(c)
			return
		}
		if err = purgeWorkspaceAudience(ctx, tx, project); err != nil {
			unavailable(c)
			return
		}
		p.Revision++
		p.Mode = req.Mode
	}
	if err = s.authorizeProject(ctx, tx, c.Request, project); err != nil {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	if tx.Commit() != nil {
		unavailable(c)
		return
	}
	success(c, http.StatusOK, p)
}

func hasCountry(mode string) bool        { return mode == "country" || mode == "both" }
func hasDevice(mode string) bool         { return mode == "device" || mode == "both" }
func validAudienceMode(mode string) bool { return mode == "off" || hasCountry(mode) || hasDevice(mode) }

func audienceDevice(agent string, mobile string) string {
	agent = strings.ToLower(agent)
	switch {
	case strings.Contains(agent, "ipad") || strings.Contains(agent, "tablet") || strings.Contains(agent, "android") && !strings.Contains(agent, "mobile") && mobile != "?1":
		return "tablet"
	case mobile == "?1" || strings.Contains(agent, "mobile"):
		return "mobile"
	case strings.Contains(agent, "windows") || strings.Contains(agent, "macintosh") || strings.Contains(agent, "x11") || strings.Contains(agent, "cros"):
		return "desktop"
	default:
		return "unknown"
	}
}

func (a *workspaceAudience) country(r *http.Request, p audiencePolicy) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	remote, addrErr := netip.ParseAddr(host)
	proto := r.Header.Values("X-Forwarded-Proto")
	// Direct TLS has no approved forwarding hop. Only the configured
	// immediate proxy can supply a country, with spoofed values stripped.
	if err != nil || addrErr != nil || r.TLS != nil || p.Proxy == "" ||
		remote.Unmap().String() != p.Proxy || len(proto) != 1 || proto[0] != "https" || !a.validProxy(p) {
		return "unknown"
	}
	values := r.Header.Values(p.Header)
	if len(values) != 1 || !checkoutCountryCode.MatchString(values[0]) || values[0] == "XX" {
		return "unknown"
	}
	return values[0]
}

func (a *workspaceAudience) buyerRequest(c *gin.Context, post bool) bool {
	r := c.Request
	host, ok := originHost(a.owner.config.CheckoutOrigin)
	return ok && r.Host == host && contactTrade.MatchString(c.Param("trade")) &&
		r.Header.Get("Sec-GPC") != "1" && r.Header.Get("DNT") != "1" &&
		exactHeader(r.Header, "Sec-Fetch-Site", "same-origin") && exactHeader(r.Header, "Sec-Fetch-Dest", "empty") &&
		(!post || exactHeader(r.Header, "Origin", a.owner.config.CheckoutOrigin))
}

type displayTicket struct {
	Trade    string `json:"trade"`
	Install  int64  `json:"install"`
	Revision int64  `json:"revision"`
	Until    int64  `json:"until"`
}

func (a *workspaceAudience) ticketMAC(raw []byte) []byte {
	mac := hmac.New(sha256.New, a.owner.csrfKey[:])
	mac.Write([]byte("coss-audience:v1\x00"))
	mac.Write(raw)
	return mac.Sum(nil)
}

func (a *workspaceAudience) encodeTicket(t displayTicket) string {
	raw, _ := json.Marshal(t)
	return base64.RawURLEncoding.EncodeToString(raw) + "." + base64.RawURLEncoding.EncodeToString(a.ticketMAC(raw))
}

func (a *workspaceAudience) parseTicket(value, trade string, now time.Time) (displayTicket, bool) {
	var t displayTicket
	b, sig, ok := strings.Cut(value, ".")
	if !ok || len(value) > 512 {
		return t, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(b)
	tag, sigErr := base64.RawURLEncoding.Strict().DecodeString(sig)
	if err != nil || sigErr != nil || !hmac.Equal(a.ticketMAC(raw), tag) || json.Unmarshal(raw, &t) != nil ||
		t.Trade != trade || t.Install < 1 || t.Revision < 1 ||
		t.Until <= now.Unix() || t.Until > now.Add(15*time.Minute).Unix() {
		return displayTicket{}, false
	}
	return t, true
}

const audienceInvoiceSQL = `
SELECT project_id,asset,created_at FROM (
 SELECT project_id,created_at,CASE method
  WHEN 'usdt.bep20' THEN 'USDT' WHEN 'usdt.ton' THEN 'USDT' WHEN 'usdt.trc20' THEN 'USDT' WHEN 'usdt.erc20' THEN 'USDT'
  WHEN 'usdc.bep20' THEN 'USDC' WHEN 'usdc.erc20' THEN 'USDC' WHEN 'bsc.bnb' THEN 'BNB' WHEN 'ton.gram' THEN 'GRAM'
  WHEN 'tron.trx' THEN 'TRX' WHEN 'ethereum.eth' THEN 'ETH' ELSE '' END AS asset
 FROM huetix_m0.orders
 WHERE trade_id=$1 AND status='waiting' AND payment_url<>'' AND payable_raw>0 AND payable_raw<'Infinity'::numeric
 AND payable_raw=trunc(payable_raw) AND created_at<=statement_timestamp() AND expires_at>statement_timestamp()
 UNION ALL
 SELECT i.project_id,i.created_at,CASE i.method WHEN 'bitcoin.btc' THEN 'BTC' WHEN 'litecoin.ltc' THEN 'LTC' ELSE '' END
 FROM huetix_utxo.invoices i JOIN huetix_utxo.cursor p ON p.network=i.network
 WHERE i.trade_id=$1 AND i.created_at<=statement_timestamp() AND p.height<i.last_eligible_height
 AND NOT EXISTS(SELECT FROM huetix_utxo.observations o WHERE o.trade_id=i.trade_id)
 AND NOT EXISTS(SELECT FROM huetix_utxo.orphaned o WHERE o.trade_id=i.trade_id)
 AND NOT EXISTS(SELECT FROM huetix_utxo.callback_outbox o WHERE o.trade_id=i.trade_id)
) invoice WHERE asset<>''`

func (a *workspaceAudience) consentTicket(c *gin.Context) {
	if !a.buyerRequest(c, false) {
		c.Status(http.StatusNoContent)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 100*time.Millisecond)
	defer cancel()
	p, err := readAudienceInstallation(ctx, a.owner.db, "")
	if err != nil || !p.Enabled {
		c.Status(http.StatusNoContent)
		return
	}
	var project, asset string
	var created time.Time
	trade := c.Param("trade")
	if err := a.owner.db.QueryRowContext(ctx, audienceInvoiceSQL, trade).Scan(&project, &asset, &created); err != nil {
		c.Status(http.StatusNoContent)
		return
	}
	policy, err := readAudienceProject(ctx, a.owner.db, project, "")
	if err != nil || policy.Mode == "off" {
		c.Status(http.StatusNoContent)
		return
	}
	if hasCountry(policy.Mode) && (p.Proxy == "" || !a.validProxy(p)) {
		c.Status(http.StatusNoContent)
		return
	}
	success(c, http.StatusOK, gin.H{"mode": policy.Mode, "ticket": a.encodeTicket(displayTicket{
		Trade: trade, Install: p.Revision, Revision: policy.Revision, Until: time.Now().Add(15 * time.Minute).Unix(),
	})})
}

func (a *workspaceAudience) firstDisplay(c *gin.Context) {
	var req struct {
		Ticket  string `json:"ticket"`
		Consent bool   `json:"consent"`
	}
	if !a.buyerRequest(c, true) || !decodeBounded(c, &req, 600) || !req.Consent {
		c.Status(http.StatusNoContent)
		return
	}
	ticket, ok := a.parseTicket(req.Ticket, c.Param("trade"), time.Now())
	if !ok {
		c.Status(http.StatusNoContent)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 150*time.Millisecond)
	defer cancel()
	if err := a.recordDisplay(ctx, c.Request, ticket); err != nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	c.Status(http.StatusNoContent)
}

func (a *workspaceAudience) recordDisplay(ctx context.Context, r *http.Request, t displayTicket) error {
	tx, err := a.owner.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	install, err := readAudienceInstallation(ctx, tx, audienceShare)
	if err != nil || !install.Enabled || install.Revision != t.Install {
		return err
	}
	var projectID, asset string
	var created time.Time
	if err = tx.QueryRowContext(ctx, audienceInvoiceSQL, t.Trade).Scan(&projectID, &asset, &created); errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	project, err := readAudienceProject(ctx, tx, projectID, audienceShare)
	if err != nil || project.Mode == "off" || project.Revision != t.Revision {
		return err
	}
	var country *string
	if hasCountry(project.Mode) {
		if install.Proxy == "" || !a.validProxy(install) {
			return nil
		}
		v := a.country(r, install)
		country = &v
	}
	var first time.Time
	err = tx.QueryRowContext(ctx, `INSERT INTO huetix_coss.audience_seen(project_id,trade_id,first_at,issued_week,asset,country)
  VALUES($1,$2,clock_timestamp(),$3,$4,$5) ON CONFLICT DO NOTHING RETURNING first_at`,
		projectID, t.Trade, audienceMonday(created).Format(time.DateOnly), asset, country).Scan(&first)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	week := audienceMonday(first).Format(time.DateOnly)
	increment := func(dimension, bucket string) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO huetix_coss.audience_weekly(project_id,week,dimension,bucket,views)
    VALUES($1,$2,$3,$4,1) ON CONFLICT (project_id,week,dimension,bucket)
    DO UPDATE SET views=least(1000000000,huetix_coss.audience_weekly.views+1)`, projectID, week, dimension, bucket)
		return err
	}
	if country != nil {
		if err = increment("country", *country); err != nil {
			return err
		}
	}
	if hasDevice(project.Mode) {
		if err = increment("device", audienceDevice(r.UserAgent(), r.Header.Get("Sec-CH-UA-Mobile"))); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func audienceMonday(t time.Time) time.Time {
	d := t.UTC().Truncate(24 * time.Hour)
	return d.AddDate(0, 0, -(int(d.Weekday())+6)%7)
}
