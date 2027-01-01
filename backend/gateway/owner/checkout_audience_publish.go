package owner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/audience"
	"github.com/smisla-net/huetix/backend/gateway/checkoutgeo"
)

// RunWorkspaceAudience publishes closed cohorts once on the server and removes
// observation-level data after five weeks. The owner report only reads the
// frozen rows. It never triggers publication or reads observations.
func RunWorkspaceAudience(ctx context.Context, db *sql.DB) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for ctx.Err() == nil {
		child, cancel := context.WithTimeout(ctx, 3*time.Second)
		_ = publishWorkspaceAudience(child, db, time.Now().UTC())
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func publishWorkspaceAudience(ctx context.Context, db *sql.DB, now time.Time) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	install, err := readAudienceInstallation(ctx, tx, audienceLock)
	if err != nil || !install.Enabled {
		return err
	}
	current := audienceMonday(now)
	for _, q := range []string{
		"DELETE FROM huetix_coss.audience_seen WHERE first_at<($1::date::timestamp AT TIME ZONE 'UTC')",
		"DELETE FROM huetix_coss.audience_weekly WHERE week<$1::date",
		"DELETE FROM huetix_coss.country_publications WHERE week<$1::date",
	} {
		if _, err = tx.ExecContext(ctx, q, current.AddDate(0, 0, -35).Format(time.DateOnly)); err != nil {
			return err
		}
	}
	if install.Proxy == "" {
		return tx.Commit()
	}
	// Country counts apply only to observed, consenting invoices. Suppress
	// the entire asset/week when any non-empty country has a small outcome.
	_, err = tx.ExecContext(ctx, publishCountrySQL, current.AddDate(0, 0, -35).Format(time.DateOnly),
		current.AddDate(0, 0, -14).Format(time.DateOnly), now, checkoutgeo.MinimumPerOutcome)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// Stock immutable M0 payment_effects contain a committed booking for that
// invoice. Its settlement authenticates the canonical inclusion time and
// exact acceptance window. UTXO uses its immutable matched block time.
// The fixed cutoff bounds on-chain inclusion, not the arrival of evidence.
// A result includes only bookings already committed at publication.
const publishCountrySQL = `
WITH cohorts AS MATERIALIZED (
 SELECT DISTINCT a.project_id,a.issued_week,a.asset
 FROM huetix_coss.audience_seen a
 JOIN huetix_coss.audience_projects p ON p.project_id=a.project_id AND p.mode IN ('country','both')
 LEFT JOIN huetix_coss.country_publications f ON (f.project_id,f.week,f.asset)=(a.project_id,a.issued_week,a.asset)
 WHERE a.country IS NOT NULL AND a.issued_week BETWEEN $1::date AND $2::date AND f.project_id IS NULL
 ORDER BY a.project_id,a.issued_week,a.asset LIMIT 128
), cells AS (
 SELECT g.project_id,g.issued_week,g.asset,a.country,
  count(*) AS ready,
  count(*) FILTER (WHERE EXISTS(
   SELECT FROM huetix_m0.payment_effects b
   WHERE (b.project_id,b.trade_id)=(a.project_id,a.trade_id)
  ) OR EXISTS(
   SELECT FROM huetix_utxo.callback_outbox b
   JOIN huetix_utxo.observations o ON (o.network,o.txid,o.vout,o.trade_id)=(b.network,b.txid,b.vout,b.trade_id)
   WHERE (b.project_id,b.trade_id)=(a.project_id,a.trade_id)
     AND o.block_time<((g.issued_week+14)::timestamp AT TIME ZONE 'UTC')
  )) AS booked
 FROM cohorts g JOIN huetix_coss.audience_seen a ON (a.project_id,a.issued_week,a.asset)=(g.project_id,g.issued_week,g.asset)
 WHERE a.country IS NOT NULL
 AND a.first_at<((g.issued_week+14)::timestamp AT TIME ZONE 'UTC')
 GROUP BY g.project_id,g.issued_week,g.asset,a.country
)
INSERT INTO huetix_coss.country_publications(project_id,week,asset,snapshot_at,cells)
SELECT project_id,issued_week,asset,$3,
 CASE WHEN min(least(booked,ready-booked))>=$4 AND count(*)<=250 THEN
  jsonb_agg(jsonb_build_object('country',country,'checkout_ready_invoices',ready,'booked_invoices',booked) ORDER BY country COLLATE "C")
 ELSE NULL END
FROM cells GROUP BY project_id,issued_week,asset
ON CONFLICT DO NOTHING`

// Ownership is checked by the ordinary owner mechanism before and after
// the short report transaction. Its installation share lock also
// serializes reads against disabling collection and purges.
func (a *workspaceAudience) report(c *gin.Context, run func(context.Context, *sql.Tx, string, audiencePolicy, audienceProjectPolicy) (any, error)) {
	s := a.owner
	merchantReportAdmission(c, func(c *gin.Context) {
		if !s.ownsProject(c) {
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
		defer cancel()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			unavailable(c)
			return
		}
		defer tx.Rollback()
		project := c.Param("project_id")
		install, err := readAudienceInstallation(ctx, tx, audienceShare)
		if err != nil {
			unavailable(c)
			return
		}
		p, err := readAudienceProject(ctx, tx, project, audienceShare)
		if err != nil {
			unavailable(c)
			return
		}
		if !install.Enabled || hasCountry(p.Mode) && (install.Proxy == "" || !a.validProxy(install)) {
			p.Mode = "off"
		}
		data, err := run(ctx, tx, project, install, p)
		if err != nil {
			unavailable(c)
			return
		}
		if err = s.authorizeProject(ctx, tx, c.Request, project); err != nil {
			if errors.Is(err, ErrUnauthorized) {
				failure(c, http.StatusForbidden, "auth.session_expired")
			} else if errors.Is(err, ErrNotFound) || errors.Is(err, sql.ErrNoRows) {
				missing(c)
			} else {
				unavailable(c)
			}
			return
		}
		if tx.Commit() != nil {
			unavailable(c)
			return
		}
		c.Header(checkoutAnalyticsProjectHeader, project)
		success(c, http.StatusOK, data)
	})
}

func (a *workspaceAudience) readAudience(c *gin.Context) {
	query, err := url.ParseQuery(c.Request.URL.RawQuery)
	key := query.Get("week")
	start, parse := time.Parse(time.DateOnly, key)
	current := audienceMonday(time.Now())
	if err != nil || len(query) != 1 || len(query["week"]) != 1 || parse != nil ||
		start.Weekday() != time.Monday || !start.Before(current) || start.Before(current.AddDate(0, 0, -28)) {
		invalid(c)
		return
	}
	a.report(c, func(ctx context.Context, tx *sql.Tx, project string, _ audiencePolicy, p audienceProjectPolicy) (any, error) {
		out := audience.Report{Week: key, Mode: p.Mode, State: "unpublished"}
		if p.Mode == "off" {
			out.State = "off"
			return out, nil
		}
		rows, err := tx.QueryContext(ctx, `SELECT dimension,bucket,views FROM huetix_coss.audience_weekly
   WHERE project_id=$1 AND week=$2`, project, key)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		countries, devices := map[string]int{}, map[string]int{}
		var countryTotal, deviceTotal int
		for rows.Next() {
			var dimension, bucket string
			var count int
			if err = rows.Scan(&dimension, &bucket, &count); err != nil {
				return nil, err
			}
			if count < 10 {
				return out, nil
			}
			if dimension == "country" {
				if !hasCountry(p.Mode) || !checkoutCountryCode.MatchString(bucket) {
					return nil, errCheckoutCountryAnalytics
				}
				countries[bucket] = count
				countryTotal += count
			} else {
				if !hasDevice(p.Mode) || (bucket != "mobile" && bucket != "tablet" && bucket != "desktop" && bucket != "unknown") {
					return nil, errCheckoutCountryAnalytics
				}
				devices[bucket] = count
				deviceTotal += count
			}
		}
		if err = rows.Err(); err != nil {
			return nil, err
		}
		if (hasCountry(p.Mode) && countryTotal == 0) || (hasDevice(p.Mode) && deviceTotal == 0) ||
			countryTotal > 1000000000 || deviceTotal > 1000000000 || p.Mode == "both" && countryTotal != deviceTotal {
			return out, nil
		}
		out.State, out.Countries, out.Devices = "available", countries, devices
		return out, nil
	})
}

func (a *workspaceAudience) readCountry(c *gin.Context) {
	f, ok := parseCountryFilters(c.Request.URL.RawQuery, true)
	cutoff := f.week.AddDate(0, 0, 14)
	if !ok || cutoff.After(time.Now()) {
		invalid(c)
		return
	}
	a.report(c, func(ctx context.Context, tx *sql.Tx, project string, _ audiencePolicy, p audienceProjectPolicy) (any, error) {
		enabled := hasCountry(p.Mode)
		data := checkoutCountryResponse(f, enabled)
		if !enabled {
			return data, nil
		}
		data.State = "not_published"
		var snapshot time.Time
		var raw []byte
		err := tx.QueryRowContext(ctx, `SELECT snapshot_at,cells FROM huetix_coss.country_publications
   WHERE project_id=$1 AND week=$2::date AND asset=$3`, project, f.week.Format(time.DateOnly), f.asset).Scan(&snapshot, &raw)
		if errors.Is(err, sql.ErrNoRows) || err == nil && raw == nil {
			return data, nil
		}
		if err != nil {
			return nil, err
		}
		var published []checkoutCountryCellV1
		if err = json.Unmarshal(raw, &published); err != nil || len(published) > 250 || snapshot.Before(cutoff) {
			return nil, errCheckoutCountryAnalytics
		}
		cells := make([]checkoutCountryCellV1, 0, len(published))
		previous := ""
		for _, cell := range published {
			if !checkoutCountryCode.MatchString(cell.Country) || previous >= cell.Country || cell.BookedInvoices < checkoutgeo.MinimumPerOutcome ||
				cell.CheckoutReadyInvoices-cell.BookedInvoices < checkoutgeo.MinimumPerOutcome {
				return nil, errCheckoutCountryAnalytics
			}
			previous = cell.Country
			if f.country == "" || f.country == cell.Country {
				cells = append(cells, cell)
			}
		}
		at, until := snapshot.UTC().Format(time.RFC3339Nano), cutoff.Format(time.RFC3339Nano)
		data.State, data.Cells, data.SnapshotAt, data.EvidenceCutoff = "available", cells, &at, &until
		return data, nil
	})
}
