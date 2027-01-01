package owner

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/linkv2"
	"github.com/smisla-net/huetix/backend/paymentcontract"
)

const unselectedLinkPage = 20
const unselectedLinkMaxOffset = 980

const activeSavedLinkDomain = `(l.checkout_host IS NULL OR EXISTS(
 SELECT FROM huetix_coss.project_checkout_domains d
 WHERE d.project_id=p.id AND d.host=l.checkout_host AND d.active
))`

const unselectedLinkScope = `
FROM huetix_m0.paylinks l JOIN huetix_m0.projects p
 ON (p.id,p.owner_username)=(l.project_id,l.owner_username)
WHERE p.owner_username=$1 AND ($2='' OR p.id=$2)
 AND l.routes='{}'::jsonb AND l.selected_method IS NULL
 AND l.selected_amount IS NULL AND l.trade_id IS NULL`

var unselectedLinkID = regexp.MustCompile(`^[0-9a-f]{64}$`)

type unselectedLinkKey struct {
	Project   string `json:"project"`
	RequestID string `json:"request_id"`
}

type unselectedLinkRow struct {
	unselectedLinkKey
	Reference  string    `json:"reference"`
	Amount     *string   `json:"amount"`
	Methods    []string  `json:"methods"`
	Expires    time.Time `json:"expires_at"`
	State      string    `json:"state"`
	CanConfirm bool      `json:"can_confirm"`
}

func (s *Service) unselectedLinks(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	var filters struct {
		Project string   `json:"project"`
		Query   string   `json:"query"`
		Methods []string `json:"methods"`
		State   string   `json:"state"`
		Oldest  bool     `json:"oldest"`
		Offset  int      `json:"offset"`
	}
	if !decodeBounded(c, &filters, 1536) || filters.Project != "" && !projectPattern.MatchString(filters.Project) ||
		len(filters.Query) > 256 || len(filters.Methods) > len(directRails) || !oneOf(filters.State, "", "waiting", "expired") ||
		filters.Offset < 0 || filters.Offset > unselectedLinkMaxOffset || filters.Offset%unselectedLinkPage != 0 {
		invalid(c)
		return
	}
	for _, method := range filters.Methods {
		if _, known := directRails[method]; !known {
			invalid(c)
			return
		}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	rows, err := s.db.QueryContext(ctx, `
SELECT p.id,l.request_id,left(coalesce(l.details->>'reference',''),128),l.fixed_amount,
       l.methods,l.expires_at,CASE WHEN l.expires_at<=statement_timestamp() THEN 'expired' ELSE 'waiting' END,
       l.checkout_host,`+activeSavedLinkDomain+unselectedLinkScope+`
 AND ($3='' OR strpos(lower(left(coalesce(l.details->>'reference',''),128)),lower($3))>0)
 AND ($4::text[] IS NULL OR string_to_array(l.methods,',') && $4)
 AND ($5='' OR (l.expires_at<=statement_timestamp())=($5='expired'))
 AND octet_length(l.methods)<=191 AND (l.fixed_amount IS NULL OR octet_length(l.fixed_amount)<=32)
 ORDER BY CASE WHEN $6 THEN l.expires_at END, l.expires_at DESC, p.id, l.request_id
 LIMIT $7 OFFSET $8`, s.config.Username, filters.Project, filters.Query, filters.Methods, filters.State, filters.Oldest, unselectedLinkPage+1, filters.Offset)
	if err != nil {
		unavailable(c)
		return
	}
	defer rows.Close()
	items := make([]unselectedLinkRow, 0, unselectedLinkPage+1)
	projects := map[string]bool{}
	if filters.Project != "" {
		projects[filters.Project] = true
	}
	for rows.Next() {
		var row unselectedLinkRow
		var methods string
		var fixed, alias sql.NullString
		var domainActive bool
		if rows.Scan(&row.Project, &row.RequestID, &row.Reference, &fixed, &methods, &row.Expires, &row.State, &alias, &domainActive) != nil {
			unavailable(c)
			return
		}
		row.Expires = row.Expires.UTC()
		row.CanConfirm = !s.config.InvoiceOnlyCheckout && row.State == "waiting" && domainActive && s.savedLinkOrigin(alias) != ""
		row.Methods = savedUnselectedMethods(methods)
		if row.Methods == nil || !savedUnselectedAmount(fixed) || !directRequest.MatchString(row.RequestID) {
			unavailable(c)
			return
		}
		if fixed.Valid {
			row.Amount = &fixed.String
		}
		if row.Reference != "" && !displayText(row.Reference, 128) {
			row.Reference = ""
		}
		projects[row.Project] = true
		items = append(items, row)
	}
	if rows.Err() != nil {
		unavailable(c)
		return
	}
	// Recheck the project scopes whose rows could leave this request.
	keys := make([]string, 0, len(projects))
	for id := range projects {
		keys = append(keys, id)
	}
	var count int
	err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM huetix_m0.projects WHERE owner_username=$1 AND id=ANY($2)`, s.config.Username, keys).Scan(&count)
	switch {
	case err != nil:
		unavailable(c)
	case count != len(keys):
		missing(c)
	case s.installationOwner(c):
		more := len(items) > unselectedLinkPage && filters.Offset < unselectedLinkMaxOffset
		success(c, http.StatusOK, gin.H{"items": items[:min(len(items), unselectedLinkPage)], "more": more})
	}
}

func savedUnselectedMethods(raw string) []string {
	methods := strings.Split(raw, ",")
	for i, method := range methods {
		if _, known := directRails[method]; !known || slices.Contains(methods[:i], method) {
			return nil
		}
	}
	return methods
}

func savedUnselectedAmount(amount sql.NullString) bool {
	return !amount.Valid || directUSD.MatchString(amount.String) && amount.String != "0.00"
}

type unselectedLinkCandidate struct {
	id, methods, format string
	alias, amount       sql.NullString
	expires             time.Time
}

func (s *Service) confirmUnselectedLink(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	c.Header("Referrer-Policy", "no-referrer")
	if s.config.InvoiceOnlyCheckout {
		unavailable(c)
		return
	}
	var key unselectedLinkKey
	if !decodeBounded(c, &key, 192) || !projectPattern.MatchString(key.Project) || !directRequest.MatchString(key.RequestID) {
		invalid(c)
		return
	}
	if !s.config.EnablePayments || s.config.Sources.OfferMethods == nil {
		unavailable(c)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	load := func() (unselectedLinkCandidate, error) {
		var row unselectedLinkCandidate
		err := s.db.QueryRowContext(ctx, `
SELECT l.id,l.methods,coalesce(l.details->>'format',''),l.checkout_host,l.fixed_amount,l.expires_at`+
			unselectedLinkScope+`
 AND l.request_id=$3 AND l.expires_at>clock_timestamp()
 AND `+activeSavedLinkDomain+`
 AND octet_length(l.methods)<=191 AND (l.fixed_amount IS NULL OR octet_length(l.fixed_amount)<=32)`,
			s.config.Username, key.Project, key.RequestID).Scan(&row.id, &row.methods, &row.format, &row.alias, &row.amount, &row.expires)
		return row, err
	}
	row, err := load()
	if errors.Is(err, sql.ErrNoRows) {
		missing(c)
		return
	}
	if err != nil {
		unavailable(c)
		return
	}
	origin := s.savedLinkOrigin(row.alias)
	methods := savedUnselectedMethods(row.methods)
	if origin == "" || !unselectedLinkID.MatchString(row.id) || methods == nil || !savedUnselectedAmount(row.amount) {
		unavailable(c)
		return
	}
	if row.format != "" {
		if _, err := linkv2.StoredQuote(ctx, s.db, row.id, row.format, row.amount); err != nil {
			unavailable(c)
			return
		}
	}
	available, err := s.config.Sources.OfferMethods(ctx, methods)
	if err != nil {
		unavailable(c)
		return
	}
	ready, err := s.hasUnselectedLinkRecipient(ctx, key.Project, available)
	if err != nil {
		unavailable(c)
		return
	}
	if !ready {
		failure(c, http.StatusConflict, "payment_not_ready")
		return
	}
	latest, err := load()
	switch {
	case errors.Is(err, sql.ErrNoRows), err == nil && latest != row:
		missing(c)
	case err != nil:
		unavailable(c)
	case s.installationOwner(c):
		success(c, http.StatusOK, gin.H{"project": key.Project, "request_id": key.RequestID,
			"checkout_url": origin + "/pay/link/" + row.id, "expires_at": row.expires.UTC()})
	}
}

func (s *Service) savedLinkOrigin(alias sql.NullString) string {
	origin := s.config.CheckoutOrigin
	admin, _ := originHost(s.config.Origin)
	checkout, _ := originHost(origin)
	if alias.Valid {
		host, valid := normalizedCheckoutDomain(alias.String)
		if !valid || host == "" || alias.String != host || host == admin || host == checkout {
			return ""
		}
		origin = "https://" + host
	}
	host, valid := originHost(origin)
	trusted, err := paymentcontract.AdmitTrustedCheckoutOrigin(origin)
	if !valid || strings.Contains(host, ":") || host == admin || err != nil || trusted.Base() != origin {
		return ""
	}
	return origin
}

// Match the saved offer against configured recipients and the current
// installation policy. The buyer issuer still checks live readiness itself.
func (s *Service) hasUnselectedLinkRecipient(ctx context.Context, project string, methods []string) (bool, error) {
	if len(methods) == 0 {
		return false, nil
	}
	var available bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT FROM huetix_m0.projects p
 CROSS JOIN unnest($3::text[]) m(method)
 WHERE p.id=$1 AND p.owner_username=$2 AND CASE m.method
  WHEN 'usdt.bep20' THEN p.current_address IS NOT NULL AND p.callback_version IS NOT NULL
  WHEN 'usdc.bep20' THEN EXISTS(SELECT FROM huetix_coss.bsc_methods b WHERE b.project_id=p.id AND b.usdc_version=p.callback_version AND p.current_address IS NOT NULL)
  WHEN 'bsc.bnb' THEN EXISTS(SELECT FROM huetix_coss.bsc_methods b WHERE b.project_id=p.id AND b.bnb_enabled AND (b.bnb_address,b.bnb_version)=(p.current_address,p.callback_version))
  WHEN 'ton.gram' THEN p.current_ton_owner_raw IS NOT NULL AND p.callback_version IS NOT NULL
  WHEN 'usdt.ton' THEN p.current_ton_owner_raw IS NOT NULL AND p.callback_version IS NOT NULL
  WHEN 'tron.trx' THEN (p.current_tron_recipient IS NOT NULL AND p.tron_callback_version IS NOT NULL)
  WHEN 'usdt.trc20' THEN (p.current_tron_recipient IS NOT NULL AND p.tron_callback_version IS NOT NULL)
  WHEN 'ethereum.eth' THEN (p.current_eth_recipient IS NOT NULL AND p.eth_callback_version IS NOT NULL)
  WHEN 'usdt.erc20' THEN (p.current_eth_recipient IS NOT NULL AND p.eth_callback_version IS NOT NULL)
  WHEN 'usdc.erc20' THEN (p.current_eth_recipient IS NOT NULL AND p.eth_callback_version IS NOT NULL)
  WHEN 'bitcoin.btc' THEN EXISTS(SELECT FROM huetix_utxo.receivers r WHERE r.project_id=p.id AND r.network='bitcoin:main' AND p.callback_version IS NOT NULL)
  WHEN 'litecoin.ltc' THEN EXISTS(SELECT FROM huetix_utxo.receivers r WHERE r.project_id=p.id AND r.network='litecoin:main' AND p.callback_version IS NOT NULL)
  ELSE FALSE END
 )`, project, s.config.Username, methods).Scan(&available)
	return available, err
}
