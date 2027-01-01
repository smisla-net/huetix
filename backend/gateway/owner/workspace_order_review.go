package owner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

type orderReviewEntry struct {
	Kind   string    `json:"kind"`
	Value  string    `json:"value"`
	At     time.Time `json:"at"`
	Author string    `json:"author"`
}

// A manual mark is an operator annotation. It is never a source of payment
// state, buyer access, ledger entries, merchant events or delivery attempts.
func (s *Service) orderReview(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	var r struct {
		Trade    string `json:"trade"`
		Day      string `json:"day"`
		Action   string `json:"action"`
		Value    string `json:"value"`
		Revision int    `json:"revision"`
		Verified bool   `json:"verified"`
	}
	if !decodeBounded(c, &r, 16384) || !contactTrade.MatchString(r.Trade) || r.Day == "" ||
		!oneOf(r.Action, "note", "manual") || r.Revision < 0 || r.Verified != (r.Action == "manual") {
		invalid(c)
		return
	}
	from, to, valid := (indexWindow{From: r.Day, To: r.Day}).bounds()
	r.Value = strings.TrimSpace(strings.ReplaceAll(r.Value, "\r\n", "\n"))
	if !valid || r.Value == "" && r.Verified || r.Value != "" && !displayText(strings.ReplaceAll(r.Value, "\n", " "), 2000) {
		invalid(c)
		return
	}
	tx, ok := s.beginProjectWrite(c)
	if !ok {
		return
	}
	defer tx.Rollback()
	project := c.Param("project_id")
	ctx, cancel := context.WithTimeout(c.Request.Context(), merchantReportBudget)
	defer cancel()
	// Resolve the trade in exactly the same day, project and catalogue as its
	// details. Fail closed on an ambiguous match across the two order stores.
	var state string
	var version int
	var raw []byte
	err := tx.QueryRowContext(ctx, workspaceIndex+`
 SELECT (SELECT state FROM invoices WHERE trade=$5),coalesce(p.revision,0),coalesce(p.settings,'[]'::jsonb)
 FROM projects i LEFT JOIN huetix_coss.preferences p ON p.scope=i.id AND p.section='order-review:'||$5
 WHERE EXISTS(SELECT FROM invoices WHERE trade=$5)`, s.config.Username, []string{project}, from, to, r.Trade).Scan(&state, &version, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		missing(c)
		return
	}
	var entries []orderReviewEntry
	if err != nil || json.Unmarshal(raw, &entries) != nil || version != len(entries) {
		unavailable(c)
		return
	}
	marked, note := false, ""
	for _, e := range entries {
		if e.Kind == "manual" {
			marked = true
		} else {
			note = e.Value
		}
	}
	if r.Revision != version || version >= 100 || r.Verified && (marked || !oneOf(state, "waiting", "expired")) {
		failure(c, 409, "order_changed")
		return
	}
	if !r.Verified && note == r.Value {
		invalid(c)
		return
	}
	entries = append(entries, orderReviewEntry{Kind: r.Action, Value: r.Value, At: time.Now().UTC(), Author: s.config.Username})
	raw, err = json.Marshal(entries)
	if err != nil {
		unavailable(c)
		return
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO huetix_coss.preferences(scope,section,revision,settings)
 VALUES($1,'order-review:'||$2,$3,$4)
 ON CONFLICT(scope,section) DO UPDATE SET revision=excluded.revision,settings=excluded.settings,changed_at=clock_timestamp()
 WHERE preferences.revision=excluded.revision-1 RETURNING revision`, project, r.Trade, version+1, string(raw)).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		failure(c, 409, "order_changed")
		return
	}
	if err != nil {
		unavailable(c)
		return
	}
	if s.commitSetupWrite(c, tx) {
		success(c, 200, gin.H{"revision": version})
	}
}
