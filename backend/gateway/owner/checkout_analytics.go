package owner

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

//go:embed checkout_analytics.sql
var checkoutAnalyticsSQL string

var errCheckoutAnalyticsEvidence = errors.New("incomplete checkout analytics evidence")

const checkoutAnalyticsProjectHeader = "X-Huetix-Report-Project"

type checkoutReadyAnalytics struct {
	State string `json:"state"`
	Count *int64 `json:"count"`
}

type checkoutAnalyticsData struct {
	projectID                      string                 // snapshot scope proof; never part of JSON or CSV rows
	From                           string                 `json:"from"`
	To                             string                 `json:"to"`
	AsOf                           string                 `json:"as_of"`
	CohortBasis                    string                 `json:"cohort_basis"`
	Coverage                       string                 `json:"coverage"`
	EligibleInvoices               int64                  `json:"eligible_invoices"`
	BookedInvoices                 int64                  `json:"booked_invoices"`
	CallbackACKRecordedInvoices    int64                  `json:"callback_ack_recorded_invoices"`
	CallbackACKNotRecordedInvoices int64                  `json:"callback_ack_not_recorded_invoices"`
	CheckoutReady                  checkoutReadyAnalytics `json:"checkout_ready"`

	Breakdown *checkoutAnalyticsBreakdown `json:"breakdown,omitempty"`
}

func (s *Service) checkoutAnalytics(c *gin.Context) {
	merchantReportAdmission(c, s.checkoutAnalyticsInScope)
}

func (s *Service) checkoutAnalyticsInScope(c *gin.Context) {
	if !s.ownsProject(c) {
		return
	}
	from, to, breakdown, ok := checkoutAnalyticsRange(c.Request.URL.RawQuery)
	if !ok {
		invalid(c)
		return
	}
	if breakdown {
		c.Writer.Header().Add("Vary", "Accept")
	}
	ctx, project := c.Request.Context(), c.Param("project_id")
	data, err := s.readCheckoutAnalyticsWithBreakdown(ctx, project, from, to, breakdown)
	if err == nil {
		applyCheckoutObservation(ctx, &data, project, from, to)
		err = s.authorizeProject(ctx, s.db, c.Request, project)
	}
	if _, live := s.session(c.Request, true); !live || errors.Is(err, ErrUnauthorized) {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, ErrNotFound) {
		missing(c)
		return
	}
	if err != nil || ctx.Err() != nil {
		unavailable(c)
		return
	}
	if wantsCheckoutAnalyticsCSV(breakdown, c.Request.Header) {
		body, err := encodeCheckoutAnalyticsCSV(data)
		if err != nil || ctx.Err() != nil {
			unavailable(c)
			return
		}
		c.Header(checkoutAnalyticsProjectHeader, data.projectID)
		c.Header("Content-Disposition", checkoutAnalyticsCSVDisposition)
		c.Data(http.StatusOK, merchantReportCSVContentType, body)
		return
	}
	c.Header(checkoutAnalyticsProjectHeader, data.projectID)
	success(c, http.StatusOK, data)
}

func (s *Service) readCheckoutAnalytics(ctx context.Context, project string, from, to time.Time) (checkoutAnalyticsData, error) {
	return s.readCheckoutAnalyticsWithBreakdown(ctx, project, from, to, false)
}

func (s *Service) readCheckoutAnalyticsWithBreakdown(ctx context.Context, project string, from, to time.Time, breakdown bool) (checkoutAnalyticsData, error) {
	data := checkoutAnalyticsData{
		From:          from.UTC().Format(time.RFC3339Nano),
		To:            to.UTC().Format(time.RFC3339Nano),
		CohortBasis:   "invoice_created_at_utc",
		Coverage:      "simple_m0_locally_recorded_verified_booked_facts",
		CheckoutReady: checkoutReadyAnalytics{State: "not_instrumented"},
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return data, err
	}
	defer tx.Rollback()
	// One shared report admission slot and transaction-local JIT setting;
	// never set connection-wide policy on the common application pool.
	if _, err = tx.ExecContext(ctx, "SET LOCAL jit=off"); err != nil {
		return data, err
	}
	var asOf time.Time
	var positive, fact, disposition bool
	const profile = ` SELECT statement_timestamp(),
      to_regclass('huetix_m0.eth_delegated_positive') IS NOT NULL,
      to_regclass('huetix_m0.eth_delegated_fact') IS NOT NULL,
      to_regclass('huetix_m0.eth_delegated_disposition') IS NOT NULL `
	if err = tx.QueryRowContext(ctx, profile).Scan(&asOf, &positive, &fact, &disposition); err != nil {
		return data, err
	}
	if asOf.IsZero() || positive != fact || fact != disposition {
		return data, errCheckoutAnalyticsEvidence
	}
	data.AsOf = asOf.UTC().Format(time.RFC3339Nano)
	query := checkoutAnalyticsSQL
	if positive {
		query = strings.Replace(query, "-- OPTIONAL_DELEGATED_EVIDENCE", merchantReportDelegated, 1)
	}
	var broken bool
	var rows []byte
	dest := []any{&data.projectID, &data.EligibleInvoices, &data.BookedInvoices, &data.CallbackACKRecordedInvoices, &broken}
	if breakdown {
		query, err = addCheckoutAnalyticsBreakdown(query)
		if err != nil {
			return data, err
		}
		dest = append(dest, &rows)
	}
	err = tx.QueryRowContext(ctx, query, project, s.config.Username, from, to, asOf).Scan(dest...)
	if err != nil {
		return data, err
	}
	if data.projectID != project || !projectPattern.MatchString(data.projectID) ||
		broken || data.EligibleInvoices < 0 || data.BookedInvoices < 0 || data.CallbackACKRecordedInvoices < 0 ||
		data.BookedInvoices > data.EligibleInvoices || data.CallbackACKRecordedInvoices > data.BookedInvoices {
		return data, errCheckoutAnalyticsEvidence
	}
	data.CallbackACKNotRecordedInvoices = data.BookedInvoices - data.CallbackACKRecordedInvoices
	if breakdown {
		data.Breakdown, err = decodeCheckoutAnalyticsBreakdown(rows, data, from, to)
		if err != nil {
			return data, err
		}
	}
	return data, tx.Commit()
}
