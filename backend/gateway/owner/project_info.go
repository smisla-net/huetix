package owner

import (
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/net/idna"
)

const ProjectInfoSchema = `
GRANT UPDATE(name) ON huetix_m0.projects TO huetix_runtime;
CREATE TABLE huetix_coss.project_checkout_domains (
	host text PRIMARY KEY,
	project_id text NOT NULL REFERENCES huetix_m0.projects(id),
	active boolean NOT NULL DEFAULT true
);
CREATE UNIQUE INDEX project_checkout_domain_active ON huetix_coss.project_checkout_domains(project_id) WHERE active;
GRANT SELECT,INSERT,UPDATE(active) ON huetix_coss.project_checkout_domains TO huetix_runtime;
`

var checkoutDomainLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
var checkoutDomainTLD = regexp.MustCompile(`^([a-z]{2,63}|xn--[a-z0-9-]{1,59})$`)
var checkoutLinkPath = regexp.MustCompile(`^/pay/link/([0-9a-f]{64})$`)

func normalizedCheckoutDomain(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", true
	}
	if len(raw) > 768 || strings.ContainsAny(raw, ":/\\%@?#\r\n\t ") {
		return "", false
	}
	host, err := idna.Lookup.ToASCII(raw)
	if err != nil || len(host) > 253 {
		return "", false
	}
	host = strings.ToLower(host)
	labels := strings.Split(host, ".")
	if len(labels) < 2 || !checkoutDomainTLD.MatchString(labels[len(labels)-1]) {
		return "", false
	}
	for _, label := range labels {
		if !checkoutDomainLabel.MatchString(label) {
			return "", false
		}
	}
	return host, true
}

type projectInfo struct {
	Name   string `json:"name"`
	Domain string `json:"domain"`
	Origin string `json:"checkout_origin"`
}

func (s *Service) projectInfo(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	project := c.Param("project_id")
	ctx := c.Request.Context()
	read := func(q ownerProjectQuery) (projectInfo, error) {
		item := projectInfo{Origin: s.config.CheckoutOrigin}
		err := q.QueryRowContext(ctx, `
			SELECT p.name,coalesce(d.host,'') FROM huetix_m0.projects p
			LEFT JOIN huetix_coss.project_checkout_domains d ON d.project_id=p.id AND d.active
			WHERE p.id=$1 AND p.owner_username=$2
		`, project, s.config.Username).Scan(&item.Name, &item.Domain)
		return item, err
	}
	if c.Request.Method == http.MethodGet {
		data, err := read(s.db)
		if errors.Is(err, sql.ErrNoRows) {
			missing(c)
		} else if err != nil {
			unavailable(c)
		} else if s.checkSetupSession(c) {
			success(c, 200, data)
		}
		return
	}
	var req struct {
		Name       string `json:"name"`
		Domain     string `json:"domain"`
		PrevName   string `json:"previous_name"`
		PrevDomain string `json:"previous_domain"`
	}
	if !decode(c, &req) || !displayText(req.Name, 128) {
		invalid(c)
		return
	}
	domain, valid := normalizedCheckoutDomain(req.Domain)
	// Admit the same public origins here that the owner can later open or copy.
	if !valid || domain != "" && s.savedLinkOrigin(sql.NullString{String: domain, Valid: true}) == "" {
		failure(c, http.StatusBadRequest, "project.domain_invalid")
		return
	}
	tx, ok := s.beginProjectWrite(c)
	if !ok {
		return
	}
	defer tx.Rollback()
	current, err := read(tx)
	if err != nil {
		unavailable(c)
		return
	}
	if current.Name != req.PrevName || current.Domain != req.PrevDomain {
		failure(c, http.StatusConflict, "project.settings_changed")
		return
	}
	if req.Name != current.Name {
		if _, err = tx.ExecContext(ctx, `UPDATE huetix_m0.projects SET name=$2 WHERE id=$1`, project, req.Name); err != nil {
			unavailable(c)
			return
		}
	}
	if current.Domain != domain {
		if _, err = tx.ExecContext(ctx, `UPDATE huetix_coss.project_checkout_domains SET active=false WHERE project_id=$1 AND active`, project); err != nil {
			unavailable(c)
			return
		}
		if domain != "" {
			// An old alias remains reserved to its project so previously
			// issued bearer links cannot start resolving to another project.
			var actual string
			err = tx.QueryRowContext(ctx, `
				INSERT INTO huetix_coss.project_checkout_domains AS d(host,project_id)
				VALUES($1,$2) ON CONFLICT(host) DO UPDATE SET active=true
				WHERE d.project_id=excluded.project_id RETURNING host
			`, domain, project).Scan(&actual)
			var pgError *pgconn.PgError
			if errors.Is(err, sql.ErrNoRows) || errors.As(err, &pgError) && pgError.Code == "23505" {
				failure(c, http.StatusConflict, "project.domain_used")
				return
			}
			if err != nil {
				unavailable(c)
				return
			}
		}
	}
	if s.commitSetupWrite(c, tx) {
		success(c, http.StatusOK, projectInfo{Name: req.Name, Domain: domain, Origin: s.config.CheckoutOrigin})
	}
}

// CheckoutAlias handles only an issued link's saved alias. Requests on any
// alias continue on the canonical checkout origin before they see credentials
// or invoke a buyer API, and no outbound connection is made by the gateway.
func (s *Service) CheckoutAlias(c *gin.Context) {
	canonical, ok := originHost(s.config.CheckoutOrigin)
	path := checkoutLinkPath.FindStringSubmatch(c.Request.URL.EscapedPath())
	if !ok || len(path) != 2 || c.Request.Method != http.MethodGet || strings.EqualFold(c.Request.Host, canonical) {
		c.Next()
		return
	}
	host, valid := normalizedCheckoutDomain(c.Request.Host)
	admin, _ := originHost(s.config.Origin)
	proxyTLS := s.config.TrustProxyTLS && exactHeader(c.Request.Header, "X-Forwarded-Proto", "https")
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	if !valid || host == "" || strings.EqualFold(host, admin) || c.Request.URL.RawQuery != "" || c.Request.URL.ForceQuery ||
		c.Request.TLS == nil && !proxyTLS {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	var found bool
	err := s.db.QueryRowContext(c.Request.Context(), `
		SELECT EXISTS(SELECT 1 FROM huetix_m0.paylinks l
		JOIN huetix_coss.project_checkout_domains d ON d.host=l.checkout_host AND d.project_id=l.project_id
		WHERE l.id=$1 AND l.checkout_host=$2)
	`, path[1], host).Scan(&found)
	if err != nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	if !found {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	c.Header("Location", s.config.CheckoutOrigin+"/pay/link/"+path[1])
	c.AbortWithStatus(http.StatusSeeOther)
}
