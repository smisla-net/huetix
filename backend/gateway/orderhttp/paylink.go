package orderhttp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/smisla-net/huetix/backend/gateway/linkv2"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

const (
	payLinkPage = "/pay/link/"
	payLinkAPI  = "/api/portal/paylinks/"
)

var (
	payLinkID          = regexp.MustCompile("^[0-9a-f]{64}$")
	payLinkRequestID   = regexp.MustCompile("^[0-9a-f]{32}$")
	errPayLinkConflict = errors.New("payment link already has different terms")
)

type payLink struct {
	format                                string
	quote                                 *linkv2.Quote
	routes                                map[string]string
	reference, purpose, support           string
	logo, accent, language                string
	project, merchant, requestID, methods string
	fixed, method, amount, trade          sql.NullString
	expired                               bool
}

// MountPayLinks connects the installed Workspace buyer shell to the ordinary order
// issuers. Stock checkout installations without that shell keep their current
// routes. The offer table is part of the corresponding stock PG migration.
func (h *Handler) MountPayLinks(router gin.IRouter) {
	store, ok := h.config.Store.(*orderstore.Store)
	if !ok || store.DB == nil || h.buyerUI == nil {
		return
	}
	db := store.DB
	router.GET("/api/admin/workspace/projects/:project_id/links", h.listPayLinkMethods)
	router.POST("/api/admin/workspace/projects/:project_id/links", func(c *gin.Context) { h.createPayLink(c, db) })
	router.GET(payLinkPage+":link_id", func(c *gin.Context) {
		privacy(c)
		if !h.admitPayLink(c) {
			return
		}
		h.serveBuyerUIPage(c)
	})
	router.GET(payLinkAPI+":link_id", func(c *gin.Context) { h.readPayLink(c, db) })
	router.POST(payLinkAPI+":link_id", func(c *gin.Context) { h.redeemPayLink(c, db) })
}

func (h *Handler) admitPayLink(c *gin.Context) bool {
	if !h.admit(c.Request, h.config.CheckoutOrigin, false) || !payLinkID.MatchString(c.Param("link_id")) {
		c.Status(http.StatusNotFound)
		return false
	}
	return true
}

func (h *Handler) listPayLinkMethods(c *gin.Context) {
	privacy(c)
	r := c.Request
	project := c.Param("project_id")
	if !h.admit(r, h.config.OwnerOrigin, false) || !projectPattern.MatchString(project) {
		c.Status(http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	if !h.authorizeOwner(c, r.WithContext(ctx), project, "payment_not_available") {
		return
	}
	methods, err := h.AvailablePayLinkMethods(ctx, []string{"usdt.bep20", "usdc.bep20", "bsc.bnb", "usdt.ton", "ton.gram",
		"usdt.trc20", "tron.trx", "usdt.erc20", "usdc.erc20", "ethereum.eth", "bitcoin.btc", "litecoin.ltc"})
	if err != nil {
		ownerError(c, http.StatusServiceUnavailable, "payment_unconfirmed")
		return
	}
	store, ok := h.config.Store.(*orderstore.Store)
	var host string
	if !ok || store.DB.QueryRowContext(ctx, `SELECT coalesce((SELECT host FROM huetix_coss.project_checkout_domains WHERE project_id=$1 AND active),'')`, project).Scan(&host) != nil {
		ownerError(c, 503, "payment_unconfirmed")
		return
	}
	var registry, local bool
	if err := store.DB.QueryRowContext(ctx, `SELECT to_regclass('huetix_coss.demo_local_projects') IS NOT NULL`).Scan(&registry); err != nil {
		ownerError(c, 503, "payment_unconfirmed")
		return
	}
	if registry {
		if err := store.DB.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT FROM huetix_coss.demo_local_projects d
 JOIN huetix_m0.projects p ON p.id=d.project_id
 JOIN huetix_m0.callback_versions initial ON (initial.project_id,initial.version)=(d.project_id,d.initial_version)
 JOIN huetix_m0.callback_versions active ON (active.project_id,active.version)=(p.id,p.callback_version)
 WHERE d.project_id=$1 AND (active.destination,active.signing_key)=(initial.destination,initial.signing_key))`, project).Scan(&local); err != nil {
			ownerError(c, 503, "payment_unconfirmed")
			return
		}
	}
	payLinkResponse(c, gin.H{"methods": methods, "host": host, "local_confirmation": local})
}

func (h *Handler) createPayLink(c *gin.Context, db *sql.DB) {
	privacy(c)
	r := c.Request
	project := c.Param("project_id")
	if !h.admit(r, h.config.OwnerOrigin, false) || !projectPattern.MatchString(project) {
		c.Status(http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	if !h.authorizeOwner(c, r, project, "payment_not_available") {
		return
	}
	if h.config.DemoCheckout {
		ownerError(c, http.StatusServiceUnavailable, "payment_not_available")
		return
	}
	values, ok := stringFieldsOptional(c, 8192, []string{"request_id", "methods"}, []string{"format", "hook", "hook_url", "hook_key", "ticket", "amount", "reference", "purpose", "support", "minutes", "host"})
	minutes := 1440
	if v, present := values["minutes"]; present {
		m, e := strconv.Atoi(v)
		if e != nil || m < 1 || m > 9999 {
			ok = false
		}
		minutes = m
	}
	if ref := values["reference"]; ref != "" && !validReference(ref) {
		ok = false
	}
	if v := values["purpose"]; len([]rune(v)) > 160 || strings.ContainsAny(v, "\r\n\x00") {
		ok = false
	}
	if v := values["support"]; v != "" {
		u, e := url.Parse(v)
		if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || len(v) > 512 || strings.ContainsAny(v, "\r\n\\") {
			ok = false
		}
	}
	contract := linkv2.Request{Format: values["format"], Mode: values["hook"], Destination: values["hook_url"], SigningKey: values["hook_key"], Ticket: values["ticket"]}
	meta := gin.H{"reference": values["reference"], "purpose": values["purpose"], "support": values["support"], "minutes": minutes}
	if contract.Format != "" {
		meta["format"] = contract.Format
	}
	details, _ := json.Marshal(meta)
	requestID := values["request_id"]
	amount, hasAmount := values["amount"]
	methods := strings.Split(values["methods"], ",")
	if !ok || !payLinkRequestID.MatchString(requestID) || len(methods) > 12 || hasAmount && !validUSD(amount) {
		ownerError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	slices.Sort(methods)
	for i, method := range methods {
		if !h.payLinkMethod(method) || (i > 0 && method == methods[i-1]) {
			ownerError(c, http.StatusBadRequest, "invalid_request")
			return
		}
	}
	canonicalMethods := strings.Join(methods, ",")
	var fixed sql.NullString
	if hasAmount {
		fixed = sql.NullString{String: payLinkUSD(amount), Valid: true}
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		ownerError(c, http.StatusServiceUnavailable, "payment_unconfirmed")
		return
	}
	defer tx.Rollback()
	var principal string
	if tx.QueryRowContext(ctx, `SELECT owner_username FROM huetix_m0.projects WHERE id=$1 FOR UPDATE`, project).Scan(&principal) != nil {
		ownerError(c, http.StatusServiceUnavailable, "payment_unconfirmed")
		return
	}
	if err := h.config.AuthorizeOwnerCreate(ctx, tx, r, project); err != nil {
		commonManualOwnerError(c, err)
		return
	}
	var rawID [32]byte
	if _, err := rand.Read(rawID[:]); err != nil {
		ownerError(c, http.StatusServiceUnavailable, "payment_unconfirmed")
		return
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.paylinks (id,project_id,owner_username,request_id,methods,fixed_amount,checkout_host,details,expires_at)
VALUES ($1,$2,$3,$4,$5,$6,(SELECT host FROM huetix_coss.project_checkout_domains WHERE project_id=$2 AND active),$7::jsonb,clock_timestamp()+$8::int*interval '1 minute') ON CONFLICT (project_id,request_id) DO NOTHING`,
		hex.EncodeToString(rawID[:]), project, principal, requestID, canonicalMethods, fixed, string(details), minutes)
	if err != nil {
		ownerError(c, http.StatusServiceUnavailable, "payment_unconfirmed")
		return
	}
	var savedID, savedMethods, alias string
	var sameDetails bool
	var savedFixed sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT id,methods,fixed_amount,coalesce(checkout_host,''),details=$4::jsonb FROM huetix_m0.paylinks
WHERE project_id=$1 AND request_id=$2 AND owner_username=$3`, project, requestID, principal, string(details)).Scan(&savedID, &savedMethods, &savedFixed, &alias, &sameDetails)
	if err != nil || !payLinkID.MatchString(savedID) {
		ownerError(c, http.StatusServiceUnavailable, "payment_unconfirmed")
		return
	}
	if asked, exists := values["host"]; exists && asked != alias {
		ownerError(c, http.StatusConflict, "payment_conflict")
		return
	}
	if !sameDetails || savedMethods != canonicalMethods || savedFixed != fixed {
		ownerError(c, http.StatusConflict, "payment_conflict")
		return
	}
	if err := linkv2.Attach(ctx, tx, savedID, project, h.config.CheckoutOrigin, contract, h.config.VerifyLinkQuote); err != nil {
		if errors.Is(err, linkv2.ErrTerms) {
			ownerError(c, http.StatusConflict, "link.terms_changed")
		} else {
			ownerError(c, http.StatusServiceUnavailable, "payment_unconfirmed")
		}
		return
	}
	if tx.Commit() != nil || h.config.OwnerProject(r, project) != nil {
		ownerError(c, http.StatusServiceUnavailable, "payment_unconfirmed")
		return
	}
	origin := h.config.CheckoutOrigin
	if alias != "" {
		origin = "https://" + alias
	}
	payLinkResponse(c, gin.H{"checkout_url": origin + payLinkPage + savedID})
}

func loadPayLink(ctx context.Context, db *sql.DB, id string) (payLink, error) {
	var l payLink
	var routes []byte
	err := db.QueryRowContext(ctx, `SELECT l.project_id,coalesce(nullif(l.details->>'merchant',''),nullif(b.settings->>'title',''),'Huetix'),l.request_id,l.methods,l.fixed_amount,l.selected_method,l.selected_amount,l.trade_id,l.expires_at<=clock_timestamp(),l.routes,coalesce(l.details->>'reference',''),CASE WHEN b.settings->>'hide_purpose'='true' THEN '' ELSE coalesce(l.details->>'purpose','') END,coalesce(nullif(l.details->>'support',''),b.settings->>'help_url',''),
 coalesce(b.settings->>'logo',''),coalesce(b.settings->>'accent',''),coalesce(b.settings->>'language',''),coalesce(l.details->>'format','')
FROM huetix_m0.paylinks l JOIN huetix_m0.projects p ON (p.id,p.owner_username)=(l.project_id,l.owner_username)
LEFT JOIN huetix_coss.preferences b ON b.scope=p.id AND b.section='profile'
WHERE l.id=$1`, id).Scan(&l.project, &l.merchant, &l.requestID, &l.methods, &l.fixed, &l.method, &l.amount, &l.trade, &l.expired, &routes, &l.reference, &l.purpose, &l.support, &l.logo, &l.accent, &l.language, &l.format)
	if err == nil {
		err = json.Unmarshal(routes, &l.routes)
	}
	if err == nil && l.format != "" {
		l.quote, err = linkv2.StoredQuote(ctx, db, id, l.format, l.fixed)
	}
	return l, err
}

func (h *Handler) buyerPayLink(c *gin.Context, ctx context.Context, db *sql.DB) (payLink, bool) {
	link, err := loadPayLink(ctx, db, c.Param("link_id"))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		ownerError(c, http.StatusNotFound, "payment_not_available")
	case err != nil:
		ownerError(c, http.StatusServiceUnavailable, "payment_unconfirmed")
	case link.expired && !link.method.Valid:
		ownerError(c, http.StatusGone, "payment_link_expired")
	default:
		return link, true
	}
	return payLink{}, false
}

func (h *Handler) readPayLink(c *gin.Context, db *sql.DB) {
	privacy(c)
	if !h.admitPayLink(c) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 8*time.Second)
	defer cancel()
	link, ok := h.buyerPayLink(c, ctx, db)
	if !ok {
		return
	}
	var checkout any
	if validTradeID(link.trade.String) {
		checkout = checkoutPrefix + link.trade.String
	}
	result := gin.H{
		"logo": link.logo, "accent": link.accent, "language": link.language,
		"reference": link.reference, "purpose": link.purpose, "support": link.support, "merchant": link.merchant, "methods": strings.Split(link.methods, ","),
		"amount": payLinkNullable(link.fixed), "selected_method": payLinkNullable(link.method),
		"selected_amount": payLinkNullable(link.amount), "checkout_path": checkout,
	}
	// The reference method in a signed price quote may differ from the
	// available settlement methods. Keep the original contract alongside
	// this short-lived view, and never filter a selected method.
	if h.config.ManagedLinkIssuance && !link.method.Valid {
		available, err := h.AvailablePayLinkMethods(ctx, strings.Split(link.methods, ","))
		if err != nil {
			ownerError(c, http.StatusServiceUnavailable, "payment_unconfirmed")
			return
		}
		result["available_methods"] = available
	}
	if link.quote != nil {
		result["quote"] = link.quote.Published()
	}
	payLinkResponse(c, result)
}

func payLinkNullable(value sql.NullString) any {
	if value.Valid {
		return value.String
	}
	return nil
}

func payLinkResponse(c *gin.Context, data gin.H) {
	c.JSON(http.StatusOK, gin.H{"code": http.StatusOK, "data": data})
}

// The same exact string feeds the offer row, issuer and retry comparisons.
func payLinkUSD(amount string) string {
	whole, decimals, _ := strings.Cut(amount, ".")
	return whole + "." + (decimals + "00")[:2]
}

func (h *Handler) redeemPayLink(c *gin.Context, db *sql.DB) {
	privacy(c)
	if !h.admitPayLink(c) {
		return
	}
	if origins := headerValues(c.Request.Header, "Origin"); len(origins) != 1 || origins[0] != h.config.CheckoutOrigin {
		ownerError(c, http.StatusForbidden, "payment_not_available")
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 18*time.Second)
	defer cancel()
	values, ok := stringFieldsOptional(c, 512, []string{"method"}, []string{"amount"})
	if !ok {
		ownerError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	link, ok := h.buyerPayLink(c, ctx, db)
	if !ok {
		return
	}
	method := values["method"]
	amount, hasAmount := values["amount"]
	if !slices.Contains(strings.Split(link.methods, ","), method) ||
		(link.fixed.Valid && hasAmount) || (!link.fixed.Valid && !validUSD(amount)) {
		ownerError(c, http.StatusBadRequest, "invalid_request")
		return
	}
	if link.fixed.Valid {
		amount = link.fixed.String
	}
	amount = payLinkUSD(amount)
	if link.method.Valid && (link.method.String != method || link.amount.String != amount) {
		ownerError(c, http.StatusConflict, "payment_conflict")
		return
	}
	if validTradeID(link.trade.String) {
		payLinkResponse(c, gin.H{"checkout_path": checkoutPrefix + link.trade.String})
		return
	}
	if !h.payLinkMethod(method) {
		ownerError(c, http.StatusServiceUnavailable, "payment_not_ready")
		return
	}

	id := c.Param("link_id")
	digest := sha256.Sum256([]byte("huetix/paylink/v1/" + c.Param("link_id")))
	intent := orderstore.Intent{ExternalOrderID: "paylink:" + hex.EncodeToString(digest[:16]), PriceUSD: amount}
	if link.format == linkv2.Format {
		external, err := linkv2.ExternalID(ctx, db, id)
		if err != nil {
			ownerError(c, http.StatusServiceUnavailable, "payment_not_ready")
			return
		}
		intent.ExternalOrderID = external
		if method == "usdt.bep20" && link.quote != nil && link.quote.Method == linkv2.ManualBSCMethod {
			intent.BSCUSDTManualQuote = link.quote
		}
	}
	if len(link.routes) > 0 {
		link.project = link.routes[method]
		if !projectPattern.MatchString(link.project) {
			ownerError(c, http.StatusServiceUnavailable, "payment_not_ready")
			return
		}
	}
	trade, err := h.issuePayLink(ctx, link.project, method, intent, func(ctx context.Context, tx *sql.Tx, project string) error {
		if tx == nil || project != link.project {
			return orderstore.ErrUnavailable
		}
		// The issuer holds the project lock. This update commits with the
		// first invoice and rolls back when issuance fails or only preflights.
		var matched string
		err := tx.QueryRowContext(ctx, `UPDATE huetix_m0.paylinks l SET selected_method=$3,selected_amount=$4
FROM huetix_m0.projects p WHERE l.id=$1 AND coalesce(l.routes->>($3::text),l.project_id)=$2
  AND (p.id,p.owner_username)=($2,l.owner_username)
  AND $3=ANY(string_to_array(l.methods,',')) AND (l.fixed_amount IS NULL OR l.fixed_amount=$4)
  AND ((l.selected_method IS NULL AND l.expires_at>clock_timestamp()) OR
       (l.selected_method,l.selected_amount)=($3,$4))
RETURNING l.id`, id, project, method, amount).Scan(&matched)
		if errors.Is(err, sql.ErrNoRows) {
			return errPayLinkConflict
		}
		if err != nil || matched != id {
			return orderstore.ErrUnavailable
		}
		return nil
	})
	if errors.Is(err, errPayLinkConflict) {
		ownerError(c, http.StatusConflict, "payment_conflict")
		return
	}
	if err != nil {
		status, code := createError(err)
		ownerError(c, status, code)
		return
	}
	if !validTradeID(trade) {
		ownerError(c, http.StatusServiceUnavailable, "payment_unconfirmed")
		return
	}
	// If the response is lost after invoice commit, the chosen terms above
	// persist and exact issuer replay restores this private projection.
	var matched string
	err = db.QueryRowContext(ctx, `UPDATE huetix_m0.paylinks l SET trade_id=$5 FROM huetix_m0.projects p
WHERE l.id=$1 AND coalesce(l.routes->>($3::text),l.project_id)=$2 AND (l.selected_method,l.selected_amount)=($3,$4)
 AND (l.trade_id IS NULL OR l.trade_id=$5) AND (p.id,p.owner_username)=($2,l.owner_username)
RETURNING l.trade_id`, id, link.project, method, amount, trade).Scan(&matched)
	if err != nil || matched != trade {
		ownerError(c, http.StatusServiceUnavailable, "payment_unconfirmed")
		return
	}
	payLinkResponse(c, gin.H{"checkout_path": checkoutPrefix + trade})
}
