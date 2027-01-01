package owner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
)

const manualFiatSavedQuoteSuffix = "/quote-preview"

type manualFiatSavedQuotePreview struct {
	Schema            string                    `json:"schema"`
	ProjectID         string                    `json:"project_id"`
	TradeType         string                    `json:"trade_type"`
	Fiat              fiatamount.Currency       `json:"fiat"`
	MinorUnits        uint8                     `json:"minor_units"`
	Money             string                    `json:"money"`
	MoneyMinor        string                    `json:"money_minor"`
	RuleState         string                    `json:"rule_state"`
	Outcome           string                    `json:"outcome"`
	IssuanceReadiness string                    `json:"issuance_readiness"`
	Quote             *manualFiatSavedBaseQuote `json:"quote"`
}

type manualFiatSavedBaseQuote struct {
	Source      string    `json:"source"`
	AmountStage string    `json:"amount_stage"`
	FiatPerUSDT string    `json:"fiat_per_usdt"`
	BaseUSDT    string    `json:"base_usdt"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func manualFiatSavedPreview(project string, amount fiatamount.ManualAmountV2, policy manualFiatOwnerPolicy,
	at time.Time) (manualFiatSavedQuotePreview, error) {
	var zero manualFiatSavedQuotePreview
	if amount.Currency() != policy.Fiat || amount.Scale() != policy.MinorUnits {
		return zero, errManualFiatOwnerPolicyUnavailable
	}
	view := manualFiatSavedQuotePreview{
		Schema: "huetix-manual-fiat-saved-quote-preview-v1", ProjectID: project,
		TradeType: fiatamount.BSCUSDTMethod, Fiat: policy.Fiat, MinorUnits: policy.MinorUnits,
		Money: amount.Decimal(), MoneyMinor: amount.Minor(), RuleState: policy.State,
		Outcome: "rule_not_active", IssuanceReadiness: "not_assessed",
	}
	if policy.State != "active" {
		return view, nil
	}
	terms := policy.Terms
	if terms == nil || at.IsZero() || terms.MaxAdjustmentCents < 0 ||
		terms.MaxAdjustmentCents > int64(fiatamount.ManualMaxAdjustmentV2) {
		return zero, errManualFiatOwnerPolicyUnavailable
	}
	switch {
	case !at.Before(terms.ExpiresAt):
		view.RuleState = "expired"
		return view, nil
	case at.Before(terms.StartsAt):
		view.RuleState = "scheduled"
		return view, nil
	}
	pair, err := fiatamount.ManualBSCUSDTPairV2(policy.Fiat)
	if err != nil {
		return zero, err
	}
	q, err := fiatamount.CalculateManualV2(amount, fiatamount.RateInput{Pair: pair, FiatPerAsset: terms.FiatPerUSDT}, fiatamount.Policy{
		MinFiatMinor: terms.MinFiatMinor, MaxFiatMinor: terms.MaxFiatMinor, MinFiatPerAsset: terms.MinFiatPerUSDT,
		MaxFiatPerAsset: terms.MaxFiatPerUSDT, MaxAdjustmentCents: uint16(terms.MaxAdjustmentCents),
	})
	switch {
	case errors.Is(err, fiatamount.ErrAmountBounds):
		view.Outcome = "amount_outside_rule"
	case errors.Is(err, fiatamount.ErrBelowQuantum):
		view.Outcome = "amount_below_quantum"
	case err != nil:
		return zero, err
	default:
		view.Outcome = "base_calculated"
		view.Quote = &manualFiatSavedBaseQuote{Source: "saved_manual_rule", AmountStage: "before_allocation",
			FiatPerUSDT: q.AppliedRate(), BaseUSDT: q.BaseAsset(), ExpiresAt: terms.ExpiresAt}
	}
	return view, nil
}

// This lives under the same explicitly admitted owner-policy profile as
// discovery. It is not a check of payment rail, balance, callback or slot
// availability, and it cannot create or query an order or contact a provider.
func (s *Service) mountManualFiatSavedQuotePreview(r gin.IRouter, read *ManualFiatOwnerPolicyReadAdmission) {
	slot := make(chan struct{}, 1)
	r.POST(manualFiatOwnerPolicyPath+manualFiatSavedQuoteSuffix, noStore, s.RequireOwner, noQuery, func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		project, code, req := c.Param("project_id"), c.Param("fiat"), c.Request
		d, ok := fiatamount.LookupManualDenominationV2(fiatamount.Currency(code))
		if !ok || !projectPattern.MatchString(project) ||
			req.URL.EscapedPath() != "/api/admin/projects/"+project+"/manual-fiat-policy/"+code+manualFiatSavedQuoteSuffix {
			missing(c)
			return
		}
		if len(req.Header.Values("Authorization")) != 0 || req.ContentLength <= 0 || req.ContentLength > 256 ||
			len(req.TransferEncoding) != 0 {
			invalid(c)
			return
		}
		req.Body = http.MaxBytesReader(c.Writer, req.Body, 256)
		var fields map[string]json.RawMessage
		var money string
		if !decode(c, &fields) || len(fields) != 1 || json.Unmarshal(fields["money"], &money) != nil {
			invalid(c)
			return
		}
		amount, err := fiatamount.ParseManualAmountV2(d.Currency, money)
		if err != nil {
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
		session, live := s.session(req, true)
		if !live {
			failure(c, http.StatusForbidden, "auth.session_expired")
			return
		}
		policies, err := s.readManualFiatOwnerPolicies(ctx, req, project, []fiatamount.Denomination{d}, read.attest)
		var pgAt, clockStarted time.Time
		if err == nil && policies[0].State == "active" {
			clockStarted = time.Now()
			err = s.db.QueryRowContext(ctx, `SELECT pg_catalog.clock_timestamp()`).Scan(&pgAt)
		}
		if err == nil {
			err = s.AuthorizeOwner(req, project)
			if current, valid := s.session(req, true); !valid || current != session {
				err = ErrUnauthorized
			}
		}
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
		// Fail closed on a rule that may have expired while the scoped
		// recheck was pending. The elapsed time is a conservative upper
		// bound dating from before the authoritative PostgreSQL sample.
		if !pgAt.IsZero() {
			pgAt = pgAt.Add(time.Since(clockStarted))
		}
		out, err := manualFiatSavedPreview(project, amount, policies[0], pgAt)
		if err != nil || ctx.Err() != nil {
			unavailable(c)
			return
		}
		success(c, http.StatusOK, out)
	})
}
