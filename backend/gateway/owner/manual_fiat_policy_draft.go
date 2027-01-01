package owner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
)

const manualFiatDraftSchema = "huetix-manual-fiat-rule-draft-v1"

type manualFiatDraftInput struct {
	Rate       string  `json:"fiat_per_usdt"`
	Minimum    string  `json:"min_fiat"`
	Maximum    string  `json:"max_fiat"`
	MinRate    string  `json:"min_fiat_per_usdt"`
	MaxRate    string  `json:"max_fiat_per_usdt"`
	StartsAt   string  `json:"starts_at"`
	ExpiresAt  string  `json:"expires_at"`
	Adjustment *uint16 `json:"max_adjustment_cents"`
}

type manualFiatDraftBound struct {
	Fiat     string `json:"fiat"`
	Minor    string `json:"minor"`
	BaseUSDT string `json:"base_usdt"`
}

type manualFiatDraftView struct {
	Schema     string               `json:"schema"`
	Fiat       fiatamount.Currency  `json:"fiat"`
	MinorUnits uint8                `json:"minor_units"`
	Saved      bool                 `json:"saved"`
	Minimum    manualFiatDraftBound `json:"minimum"`
	Maximum    manualFiatDraftBound `json:"maximum"`
}

// Preview is not a grant, a publication payload, a market observation or a
// reservation. Never accept actor, revisions, addresses or callbacks from this
// draft. Actual publication must build fresh authoritative terms separately.
func previewManualFiatDraft(denom fiatamount.Denomination, in manualFiatDraftInput, now time.Time) (manualFiatDraftView, bool) {
	var empty manualFiatDraftView
	start, e1 := time.Parse(time.RFC3339, in.StartsAt)
	end, e2 := time.Parse(time.RFC3339, in.ExpiresAt)
	if in.Adjustment == nil || e1 != nil || e2 != nil ||
		start.UTC().Format(time.RFC3339) != in.StartsAt || end.UTC().Format(time.RFC3339) != in.ExpiresAt {
		return empty, false
	}
	lower, e1 := fiatamount.ParseManualAmountV2(denom.Currency, in.Minimum)
	upper, e2 := fiatamount.ParseManualAmountV2(denom.Currency, in.Maximum)
	pair, e3 := fiatamount.ManualBSCUSDTPairV2(denom.Currency)
	if e1 != nil || e2 != nil || e3 != nil {
		return empty, false
	}
	bounds := fiatorder.ManualBoundsV2{
		MinFiatMinor: lower.Minor(), MaxFiatMinor: upper.Minor(),
		MinFiatPerAsset: in.MinRate, MaxFiatPerAsset: in.MaxRate, MaxAdjustmentCents: *in.Adjustment,
	}
	if fiatorder.ValidateManualRuleValuesV2(fiatorder.ManualRuleValuesV2{
		Currency: denom.Currency, FiatPerAsset: in.Rate, Bounds: bounds,
		RecordedAt: now.UTC().Truncate(time.Microsecond), StartsAt: start, ExpiresAt: end,
	}) != nil {
		return empty, false
	}
	rate := fiatamount.RateInput{Pair: pair, FiatPerAsset: in.Rate}
	lo, e1 := fiatamount.CalculateManualV2(lower, rate, bounds.Policy())
	hi, e2 := fiatamount.CalculateManualV2(upper, rate, bounds.Policy())
	if e1 != nil || e2 != nil {
		return empty, false
	}
	return manualFiatDraftView{
		Schema: manualFiatDraftSchema, Fiat: denom.Currency, MinorUnits: denom.MinorUnits,
		Minimum: manualFiatDraftBound{Fiat: lower.Decimal(), Minor: lower.Minor(), BaseUSDT: lo.BaseAsset()},
		Maximum: manualFiatDraftBound{Fiat: upper.Decimal(), Minor: upper.Minor(), BaseUSDT: hi.BaseAsset()},
	}, true
}

func decodeManualFiatDraft(c *gin.Context, in *manualFiatDraftInput) bool {
	var wire map[string]json.RawMessage
	if !decode(c, &wire) || len(wire) != 8 {
		return false
	}
	// Struct decoding alone permits Unicode simple-fold key aliases. Count
	// and match exact keys first; only flat, strictly typed fields are valid.
	for key, dst := range map[string]any{
		"fiat_per_usdt": &in.Rate, "min_fiat": &in.Minimum, "max_fiat": &in.Maximum,
		"min_fiat_per_usdt": &in.MinRate, "max_fiat_per_usdt": &in.MaxRate,
		"starts_at": &in.StartsAt, "expires_at": &in.ExpiresAt, "max_adjustment_cents": &in.Adjustment,
	} {
		if raw, found := wire[key]; !found || json.Unmarshal(raw, dst) != nil {
			return false
		}
	}
	return true
}

// Register only as part of explicitly admitted owner policy read. Uses the
// ordinary session and project permission, with no rate-table access, grant,
// external request or publication. All returned money is derived from the
// submitted draft and the immutable currency catalogue.
func (s *Service) mountManualFiatDraft(r gin.IRouter, slot chan struct{}) {
	r.POST(manualFiatOwnerPolicyPath+"/draft-preview", noStore, s.RequireOwner, noQuery, func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		project, code, req := c.Param("project_id"), c.Param("fiat"), c.Request
		denom, ok := fiatamount.LookupManualDenominationV2(fiatamount.Currency(code))
		if !ok || !projectPattern.MatchString(project) ||
			req.URL.EscapedPath() != "/api/admin/projects/"+project+"/manual-fiat-policy/"+code+"/draft-preview" {
			missing(c)
			return
		}
		if len(req.Header.Values("Authorization")) != 0 || req.ContentLength <= 0 || req.ContentLength > 2048 || len(req.TransferEncoding) != 0 {
			invalid(c)
			return
		}
		var in manualFiatDraftInput
		if !decodeManualFiatDraft(c, &in) {
			invalid(c)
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
		err := s.AuthorizeOwner(req, project)
		switch {
		case errors.Is(err, ErrUnauthorized):
			failure(c, http.StatusForbidden, "auth.session_expired")
			return
		case errors.Is(err, ErrNotFound):
			missing(c)
			return
		case err != nil || ctx.Err() != nil:
			unavailable(c)
			return
		}
		view, valid := previewManualFiatDraft(denom, in, time.Now())
		if _, live := s.session(req, true); !live {
			failure(c, http.StatusForbidden, "auth.session_expired")
			return
		}
		if ctx.Err() != nil {
			unavailable(c)
			return
		}
		if !valid {
			invalid(c)
			return
		}
		success(c, http.StatusOK, view)
	})
}
