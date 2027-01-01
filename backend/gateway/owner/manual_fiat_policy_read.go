package owner

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
)

const (
	manualFiatOwnerPolicyBasePath = "/api/admin/projects/:project_id/manual-fiat-policy"
	manualFiatOwnerPolicyPath     = manualFiatOwnerPolicyBasePath + "/:fiat"
	manualFiatComparisonMax       = 6
)

var errManualFiatOwnerPolicyUnavailable = errors.New("manual fiat owner policy projection unavailable")

type manualFiatOwnerPolicy struct {
	Fiat       fiatamount.Currency   `json:"fiat"`
	MinorUnits uint8                 `json:"minor_units"`
	State      string                `json:"state"`
	Terms      *manualFiatOwnerTerms `json:"terms"`
}

type manualFiatOwnerPolicyComparison struct {
	ProjectID string                  `json:"project_id"`
	Policies  []manualFiatOwnerPolicy `json:"policies"`
}

type manualFiatOwnerTerms struct {
	FiatPerUSDT        string    `json:"fiat_per_usdt"`
	RecordedAt         time.Time `json:"recorded_at"`
	StartsAt           time.Time `json:"starts_at"`
	ExpiresAt          time.Time `json:"expires_at"`
	MinFiatMinor       string    `json:"min_fiat_minor"`
	MaxFiatMinor       string    `json:"max_fiat_minor"`
	MinFiatPerUSDT     string    `json:"min_fiat_per_usdt"`
	MaxFiatPerUSDT     string    `json:"max_fiat_per_usdt"`
	MaxAdjustmentCents int64     `json:"max_adjustment_cents"`
}

// ManualFiatOwnerPolicyReadAdmission seals the explicitly qualified, optional
// projection to one restricted pool, checkout origin and current schema attestation.
type ManualFiatOwnerPolicyReadAdmission struct {
	db             *sql.DB
	checkoutOrigin string
	attest         func(context.Context, *sql.Tx) error
}

// AdmitManualFiatOwnerPolicyRead qualifies catalog metadata in one read-only
// snapshot. It is called by a deliberate commissioning choice, not by NewHTTP
// or the default startup. It never probes a project or executes the projection.
func AdmitManualFiatOwnerPolicyRead(ctx context.Context, db *sql.DB, checkoutOrigin string,
	attest func(context.Context, *sql.Tx) error) (*ManualFiatOwnerPolicyReadAdmission, error) {
	if _, ok := originHost(checkoutOrigin); ctx == nil || db == nil || !ok || attest == nil {
		return nil, errManualFiatOwnerPolicyUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, errManualFiatOwnerPolicyUnavailable
	}
	defer tx.Rollback()
	if err := attest(ctx, tx); err != nil || attestManualFiatOwnerPolicyProjection(ctx, tx) != nil ||
		tx.Rollback() != nil || ctx.Err() != nil {
		return nil, errManualFiatOwnerPolicyUnavailable
	}
	return &ManualFiatOwnerPolicyReadAdmission{db: db, checkoutOrigin: checkoutOrigin, attest: attest}, nil
}

// ManualFiatMarketSample shows an already observed qualified automatic
// input. It is not a project policy, price override, or issuer contract.
type ManualFiatMarketSample struct {
	Source      string    `json:"source"`
	FiatPerUSDT string    `json:"fiat_per_usdt"`
	ObservedAt  time.Time `json:"observed_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// The lookup is bound by stock server composition. It performs a bounded
// local snapshot read only, with no network, DB, issuer or caller input.
type ManualFiatMarketLookup func(fiatamount.Currency) (ManualFiatMarketSample, bool)

type manualFiatAutomaticView struct {
	State string                  `json:"state"`
	Terms *ManualFiatMarketSample `json:"terms"`
}

type manualFiatComparisonView struct {
	Schema    string                  `json:"schema"`
	Fiat      fiatamount.Currency     `json:"fiat"`
	Manual    manualFiatOwnerPolicy   `json:"manual"`
	Automatic manualFiatAutomaticView `json:"automatic"`
}

var manualFiatMarketDecimal = regexp.MustCompile(`^(0|[1-9][0-9]*)([.][0-9]+)?$`)

func manualFiatMarketView(lookup ManualFiatMarketLookup, currency fiatamount.Currency, now time.Time) manualFiatAutomaticView {
	out := manualFiatAutomaticView{State: "no_qualified_source"}
	if lookup == nil {
		return out
	}
	sample, qualify := lookup(currency)
	if !qualify {
		return out
	}
	out.State = "not_observed"
	if sample == (ManualFiatMarketSample{}) {
		return out
	}
	switch sample.Source {
	case "dexpaprika", "coinbase_exchange", "kraken_spot":
	default:
		return out
	}
	if sample.ObservedAt.IsZero() || sample.ObservedAt.After(now) || !sample.ExpiresAt.After(sample.ObservedAt) ||
		len(sample.FiatPerUSDT) > 64 || !manualFiatMarketDecimal.MatchString(sample.FiatPerUSDT) ||
		!strings.ContainsAny(sample.FiatPerUSDT, "123456789") {
		return out
	}
	if !now.Before(sample.ExpiresAt) {
		out.State = "stale"
		return out
	}
	out.State, out.Terms = "available", &sample
	return out
}

// MountManualFiatOwnerPolicyRead registers a prequalified route without SQL.
// Each authorized request reattests both catalogs in its own snapshot; this
// selection cannot grant SQL capability, quote-lock or write an order.
func (s *Service) MountManualFiatOwnerPolicyRead(r gin.IRouter, read *ManualFiatOwnerPolicyReadAdmission) error {
	return s.mountManualFiatOwnerPolicyRead(r, read, nil)
}

// MountManualFiatOwnerPolicyReadWithComparison keeps the original GET wire
// intact while offering one explicit comparison request on the same scope.
func (s *Service) MountManualFiatOwnerPolicyReadWithComparison(r gin.IRouter, read *ManualFiatOwnerPolicyReadAdmission,
	lookup ManualFiatMarketLookup) error {
	if lookup == nil {
		return errManualFiatOwnerPolicyUnavailable
	}
	return s.mountManualFiatOwnerPolicyRead(r, read, lookup)
}

func (s *Service) mountManualFiatOwnerPolicyRead(r gin.IRouter, read *ManualFiatOwnerPolicyReadAdmission,
	lookup ManualFiatMarketLookup) error {
	if s == nil || s.db == nil || r == nil || read == nil || read.db != s.db ||
		read.checkoutOrigin != s.config.CheckoutOrigin || read.attest == nil {
		return errManualFiatOwnerPolicyUnavailable
	}
	host, ok := originHost(s.config.CheckoutOrigin)
	if !ok || host == s.host {
		return errManualFiatOwnerPolicyUnavailable
	}
	attest := read.attest
	slot := make(chan struct{}, 1)
	serve := func(c *gin.Context, project string, denom []fiatamount.Denomination, batch, marketComparison bool) {
		req := c.Request
		if req.ContentLength != 0 || len(req.TransferEncoding) != 0 {
			invalid(c)
			return
		}
		session, live := s.session(req, true)
		if !live {
			failure(c, http.StatusForbidden, "auth.session_expired")
			return
		}
		select {
		case slot <- struct{}{}:
			defer func() { <-slot }()
		default:
			unavailable(c)
			return
		}
		ctx, cancel := context.WithTimeout(req.Context(), 3*time.Second)
		defer cancel()
		req = req.WithContext(ctx)
		views, err := s.readManualFiatOwnerPolicies(ctx, req, project, denom, attest)
		if err == nil {
			err = s.AuthorizeOwner(req, project)
			// The last project check can wait on SQL. Do not release either
			// a single policy or a comparison to a revoked/replaced session.
			if current, valid := s.session(req, true); !valid || current != session {
				err = ErrUnauthorized
			}
		}
		switch {
		case errors.Is(err, ErrUnauthorized):
			failure(c, http.StatusForbidden, "auth.session_expired")
		case errors.Is(err, ErrNotFound):
			missing(c)
		case err != nil || ctx.Err() != nil:
			unavailable(c)
		case marketComparison:
			market := manualFiatMarketView(lookup, denom[0].Currency, time.Now())
			if ctx.Err() != nil {
				unavailable(c)
				return
			}
			success(c, http.StatusOK, manualFiatComparisonView{
				Schema: "huetix-owner-fiat-rate-comparison-v1", Fiat: denom[0].Currency, Manual: views[0], Automatic: market,
			})
		case batch:
			success(c, http.StatusOK, manualFiatOwnerPolicyComparison{ProjectID: project, Policies: views})
		default:
			success(c, http.StatusOK, views[0])
		}
	}
	single := func(comparison bool) gin.HandlerFunc {
		return func(c *gin.Context) {
			c.Header("X-Content-Type-Options", "nosniff")
			project, code, req := c.Param("project_id"), c.Param("fiat"), c.Request
			denom, ok := fiatamount.LookupManualDenominationV2(fiatamount.Currency(code))
			path := "/api/admin/projects/" + project + "/manual-fiat-policy/" + code
			if comparison {
				path += "/comparison"
			}
			if !ok || !projectPattern.MatchString(project) || req.URL.EscapedPath() != path {
				missing(c)
				return
			}
			serve(c, project, []fiatamount.Denomination{denom}, false, comparison)
		}
	}
	r.GET(manualFiatOwnerPolicyPath, noStore, s.RequireOwner, noQuery, single(false))
	if lookup != nil {
		r.GET(manualFiatOwnerPolicyPath+"/comparison", noStore, s.RequireOwner, noQuery, single(true))
	}
	s.mountManualFiatDraft(r, slot)
	r.GET(manualFiatOwnerPolicyBasePath, noStore, s.RequireOwner, func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		project, req := c.Param("project_id"), c.Request
		if !projectPattern.MatchString(project) || req.URL.EscapedPath() != "/api/admin/projects/"+project+"/manual-fiat-policy" {
			missing(c)
			return
		}
		denom, ok := parseManualFiatOwnerComparison(req.URL.RawQuery)
		if !ok {
			invalid(c)
			return
		}
		serve(c, project, denom, true, false)
	})
	return nil
}

func parseManualFiatOwnerComparison(raw string) ([]fiatamount.Denomination, bool) {
	const one = len("fiat=JPY")
	if len(raw) < 2*one+1 || len(raw) > manualFiatComparisonMax*(one+1)-1 {
		return nil, false
	}
	parts := strings.Split(raw, "&")
	if len(parts) < 2 || len(parts) > manualFiatComparisonMax {
		return nil, false
	}
	seen := make(map[fiatamount.Currency]struct{}, len(parts))
	out := make([]fiatamount.Denomination, 0, len(parts))
	for _, part := range parts {
		code, canonical := strings.CutPrefix(part, "fiat=")
		denom, supported := fiatamount.LookupManualDenominationV2(fiatamount.Currency(code))
		if !canonical || !supported || code != string(denom.Currency) {
			return nil, false
		}
		if _, duplicate := seen[denom.Currency]; duplicate {
			return nil, false
		}
		seen[denom.Currency] = struct{}{}
		out = append(out, denom)
	}
	return out, true
}

const manualFiatOwnerReadSQL = `
SELECT state,fiat,minor_units,fiat_per_usdt,recorded_at,starts_at,expires_at,
       min_fiat_minor,max_fiat_minor,min_fiat_per_usdt,max_fiat_per_usdt,max_adjustment_cents
FROM huetix_m0.read_manual_fiat_owner_policy_v1($1::pg_catalog.text,$2::pg_catalog.text,
      $3::pg_catalog.text,$4::pg_catalog.text) LIMIT 2`

func (s *Service) readManualFiatOwnerPolicies(ctx context.Context, req *http.Request, project string,
	denoms []fiatamount.Denomination, attest func(context.Context, *sql.Tx) error) ([]manualFiatOwnerPolicy, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := s.authorizeProject(ctx, tx, req, project); err != nil {
		return nil, err
	}
	session, live := s.session(req, true)
	if !live {
		return nil, ErrUnauthorized
	}
	if err := attest(ctx, tx); err != nil || attestManualFiatOwnerPolicyProjection(ctx, tx) != nil {
		return nil, errManualFiatOwnerPolicyUnavailable
	}
	// The exact Installed projection derives statuses from transaction_timestamp().
	// One snapshot and clock for all policies; no partial output on any refusal.
	// Neither identity nor checkout origin is controlled by the browser.
	views := make([]manualFiatOwnerPolicy, 0, len(denoms))
	for _, denom := range denoms {
		rows, err := tx.QueryContext(ctx, manualFiatOwnerReadSQL, project, session.Admin, string(denom.Currency), s.config.CheckoutOrigin)
		if err != nil {
			return nil, errManualFiatOwnerPolicyUnavailable
		}
		view, err := scanManualFiatOwnerPolicy(rows, denom)
		rows.Close()
		if err != nil {
			return nil, errManualFiatOwnerPolicyUnavailable
		}
		views = append(views, view)
	}
	if tx.Commit() != nil {
		return nil, errManualFiatOwnerPolicyUnavailable
	}
	return views, nil
}

func scanManualFiatOwnerPolicy(rows *sql.Rows, denom fiatamount.Denomination) (manualFiatOwnerPolicy, error) {
	var zero manualFiatOwnerPolicy
	var state, code string
	var scale int
	var rate, min, max, minRate, maxRate sql.NullString
	var recorded, starts, expires sql.NullTime
	var capCents sql.NullInt64
	if !rows.Next() || rows.Scan(&state, &code, &scale, &rate, &recorded, &starts, &expires, &min, &max, &minRate, &maxRate, &capCents) != nil ||
		rows.Next() || rows.Err() != nil || code != string(denom.Currency) || scale != int(denom.MinorUnits) {
		return zero, errManualFiatOwnerPolicyUnavailable
	}

	view := manualFiatOwnerPolicy{Fiat: denom.Currency, MinorUnits: denom.MinorUnits, State: state}
	if state == "missing" {
		if rate.Valid || min.Valid || max.Valid || minRate.Valid || maxRate.Valid || recorded.Valid || starts.Valid || expires.Valid || capCents.Valid {
			return zero, errManualFiatOwnerPolicyUnavailable
		}
		return view, nil
	}
	switch state {
	case "inactive", "scheduled", "expired", "active":
	default:
		return zero, errManualFiatOwnerPolicyUnavailable
	}
	if !rate.Valid || !min.Valid || !max.Valid || !minRate.Valid || !maxRate.Valid ||
		!capCents.Valid || !recorded.Valid || !starts.Valid || !expires.Valid {
		return zero, errManualFiatOwnerPolicyUnavailable
	}
	terms := manualFiatOwnerTerms{
		FiatPerUSDT: rate.String, RecordedAt: recorded.Time.UTC(), StartsAt: starts.Time.UTC(), ExpiresAt: expires.Time.UTC(),
		MinFiatMinor: min.String, MaxFiatMinor: max.String, MinFiatPerUSDT: minRate.String, MaxFiatPerUSDT: maxRate.String,
		MaxAdjustmentCents: capCents.Int64,
	}
	if !terms.valid(denom.Currency) {
		// Stored metadata is not trustworthy when it would be rejected by
		// the same mechanism that consumes it. Do not label it missing.
		return zero, errManualFiatOwnerPolicyUnavailable
	}
	view.Terms = &terms
	return view, nil
}

func (t manualFiatOwnerTerms) valid(currency fiatamount.Currency) bool {
	if t.MaxAdjustmentCents < 0 || t.MaxAdjustmentCents > int64(fiatamount.ManualMaxAdjustmentV2) {
		return false
	}
	return fiatorder.ValidateManualRuleValuesV2(fiatorder.ManualRuleValuesV2{
		Currency: currency, FiatPerAsset: t.FiatPerUSDT,
		RecordedAt: t.RecordedAt, StartsAt: t.StartsAt, ExpiresAt: t.ExpiresAt,
		Bounds: fiatorder.ManualBoundsV2{
			MinFiatMinor: t.MinFiatMinor, MaxFiatMinor: t.MaxFiatMinor,
			MinFiatPerAsset: t.MinFiatPerUSDT, MaxFiatPerAsset: t.MaxFiatPerUSDT,
			MaxAdjustmentCents: uint16(t.MaxAdjustmentCents),
		},
	}) == nil
}
