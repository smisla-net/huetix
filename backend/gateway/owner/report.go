package owner

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"time"

	"github.com/gin-gonic/gin"
)

const overviewProjectLimit = 1000

type overviewReportProject struct {
	ID     string        `json:"project_id"`
	Name   string        `json:"name"`
	Totals []reportTotal `json:"totals"`
}

func sameOverviewProject(a, b overviewReportProject) bool {
	return a.ID == b.ID && a.Name == b.Name
}

func (s *Service) workspaceOverview(c *gin.Context) {
	var req struct {
		Project string `json:"project"`
		From    string `json:"from"`
		To      string `json:"to"`
		Live    bool   `json:"live"`
	}
	if !decode(c, &req) || (req.Project != "" && !projectPattern.MatchString(req.Project)) {
		invalid(c)
		return
	}
	valid := workspaceReportDays(req.From, req.To)
	if req.Live {
		today := time.Now().UTC().Truncate(24 * time.Hour)
		start, err := time.Parse(time.DateOnly, req.From)
		valid = err == nil && req.To == today.AddDate(0, 0, 1).Format(time.DateOnly) && !start.After(today) && today.Sub(start) <= 30*24*time.Hour
	}
	if !valid {
		invalid(c)
		return
	}
	from, _ := time.Parse(time.DateOnly, req.From)
	to, _ := time.Parse(time.DateOnly, req.To)
	merchantReportAdmission(c, func(c *gin.Context) {
		ctx := c.Request.Context()
		projects, days, asOf, utxoEvidence, err := s.readWorkspaceOverview(ctx, from, to, req.Project)
		// Re-read the set outside the old snapshot. Revoked or reassigned
		// projects prevent the entire old aggregate from being disclosed.
		if err == nil {
			var current []overviewReportProject
			current, err = overviewReportProjects(ctx, s.db, s.config.Username, req.Project)
			if err == nil && !slices.EqualFunc(projects, current, sameOverviewProject) {
				err = errReportEvidence
			}
		}
		if _, valid := s.session(c.Request, true); !valid {
			failure(c, http.StatusForbidden, "auth.session_expired")
			return
		}
		if err != nil || ctx.Err() != nil {
			unavailable(c)
			return
		}
		success(c, http.StatusOK, gin.H{
			"from": req.From, "to": req.To, "as_of": asOf.UTC().Format(time.RFC3339Nano),
			"coverage": reportCoverage, "utxo_evidence": utxoEvidence, "projects": projects, "days": days,
		})
	})
}

func workspaceReportDays(start, end string) bool {
	from, fromErr := time.Parse(time.DateOnly, start)
	to, toErr := time.Parse(time.DateOnly, end)
	return fromErr == nil && toErr == nil && from.Format(time.DateOnly) == start && to.Format(time.DateOnly) == end &&
		from.Year() >= 1 && to.After(from) && to.Sub(from) <= 31*24*time.Hour && !to.After(time.Now().UTC().Truncate(24*time.Hour))
}

func (s *Service) readWorkspaceOverview(ctx context.Context, from, to time.Time, projectID string) ([]overviewReportProject, []overviewReceiptDay, time.Time, bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, nil, time.Time{}, false, err
	}
	defer tx.Rollback()
	var asOf time.Time
	if err := tx.QueryRowContext(ctx, "SELECT transaction_timestamp()").Scan(&asOf); err != nil {
		return nil, nil, asOf, false, err
	}
	// A partial current day ends at the read snapshot, never in the future.
	if to.After(asOf) {
		to = asOf
	}
	projects, err := overviewReportProjects(ctx, tx, s.config.Username, projectID)
	if err != nil {
		return nil, nil, asOf, false, err
	}
	var utxoEvidence bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('huetix_utxo.invoices') IS NOT NULL
		AND to_regclass('huetix_utxo.callback_outbox') IS NOT NULL
		AND to_regclass('huetix_utxo.observations') IS NOT NULL`).Scan(&utxoEvidence); err != nil {
		return nil, nil, asOf, false, err
	}
	daily := make(map[overviewDayKey]overviewDayTotals)
	if len(projects) != 0 {
		query, _, err := prepareMerchantReport(ctx, tx)
		if err != nil {
			return nil, nil, asOf, false, err
		}
		query, err = workspaceDailyReportQuery(query)
		if err != nil {
			return nil, nil, asOf, false, err
		}
		ids := make([]string, len(projects))
		for i := range projects {
			ids[i] = projects[i].ID
		}
		totals, err := collectWorkspaceReport(ctx, tx, query, false, daily, ids, s.config.Username, from, to)
		if err != nil {
			return nil, nil, asOf, false, err
		}
		for i := range projects {
			projects[i].Totals = totals[projects[i].ID]
		}
		if utxoEvidence {
			extra, err := collectWorkspaceReport(ctx, tx, workspaceUTXOReport, true, daily, ids, from, to)
			if err != nil {
				return nil, nil, asOf, false, err
			}
			for i := range projects {
				projects[i].Totals = append(projects[i].Totals, extra[projects[i].ID]...)
			}
		}
	}
	return projects, workspaceDailyRows(daily), asOf, utxoEvidence, tx.Commit()
}

func overviewReportProjects(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, username, projectID string) ([]overviewReportProject, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, name FROM huetix_m0.projects
		WHERE owner_username=$1 AND ($2::text='' OR id=$2) ORDER BY id COLLATE "C" LIMIT $3`, username, projectID, overviewProjectLimit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	projects := []overviewReportProject{}
	for rows.Next() {
		var project overviewReportProject
		if err := rows.Scan(&project.ID, &project.Name); err != nil {
			return nil, err
		}
		if len(projects) == overviewProjectLimit {
			return nil, errReportEvidence
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if projectID != "" && len(projects) != 1 {
		return nil, errReportEvidence
	}
	return projects, nil
}
