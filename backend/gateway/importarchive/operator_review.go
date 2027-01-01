// Package importarchive reviews offline BEpusdt closed-history projections.
package importarchive

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/smisla-net/huetix/backend/gateway/bepusdtimport"
)

// OperatorReview holds one bounded, strictly decoded offline projection.
// Callers must have independently admitted the source installation and
// input reader. There is no file, database, HTTP, or authorization lookup.
type OperatorReview struct {
	source bepusdtimport.Snapshot
	input  string
}

type ReviewGroup struct {
	Group     string `json:"source_group"`
	ProjectID string `json:"project_id,omitempty"`
	Rows      int    `json:"source_rows"`
	Mappable  bool   `json:"mappable"`
}

type ReviewView struct {
	ProjectionSHA256 string               `json:"projection_sha256"`
	ReviewSHA256     string               `json:"review_sha256"`
	Groups           []ReviewGroup        `json:"groups"`
	History          bepusdtimport.Report `json:"closed_history_review"`
}

// OpenOperatorReview accepts only a finite, already projected offline stream.
// The expected source comes from the operator's trusted inventory, never the
// stream alone. No wallet addresses or settings are kept in the review.
func OpenOperatorReview(input io.Reader, expectedOrigin string) (*OperatorReview, error) {
	if !hexID(expectedOrigin, 32) {
		return nil, ErrScope
	}
	projected, digest, err := bepusdtimport.DecodeArchive(input)
	if err != nil || !hexID(digest, 64) {
		return nil, ErrPlan
	}
	if projected.Origin != expectedOrigin {
		return nil, ErrScope
	}
	projected.Wallets, projected.RateSuggestions, projected.TimeoutSeconds = nil, nil, ""
	return &OperatorReview{source: projected, input: digest}, nil
}

func (r *OperatorReview) ViewInvoiceMappings(mappings []bepusdtimport.Mapping, exceptions []bepusdtimport.InvoiceMapping, target bepusdtimport.Target) (ReviewView, error) {
	return r.view(mappings, exceptions, target, true)
}

func (r *OperatorReview) view(mappings []bepusdtimport.Mapping, exceptions []bepusdtimport.InvoiceMapping, target bepusdtimport.Target, includeMappingFacts bool) (ReviewView, error) {
	if r == nil || !hexID(r.input, 64) {
		return ReviewView{}, ErrPlan
	}
	target.Wallets = nil
	var report bepusdtimport.Report
	var err error
	if includeMappingFacts {
		report, err = bepusdtimport.PreviewWithInvoiceMappings(r.source, mappings, exceptions, target)
	} else {
		report, err = bepusdtimport.Preview(r.source, mappings, target)
	}
	if err != nil {
		return ReviewView{}, ErrPlan
	}
	counts := make(map[string]int)
	for _, row := range r.source.Orders {
		counts[row.Group]++
	}
	projects := make(map[string]string)
	for _, mapping := range mappings {
		if counts[mapping.Group] == 0 {
			return ReviewView{}, ErrPlan
		}
		projects[mapping.Group] = mapping.ProjectID
	}
	out := ReviewView{ProjectionSHA256: r.input, Groups: make([]ReviewGroup, 0, len(counts)), History: report}
	for group, n := range counts {
		out.Groups = append(out.Groups, ReviewGroup{Group: group, ProjectID: projects[group], Rows: n,
			Mappable: group != bepusdtimport.SQLiteUnassignedGroup})
	}
	sort.Slice(out.Groups, func(i, j int) bool { return out.Groups[i].Group < out.Groups[j].Group })
	fields := []string{r.input, r.source.Origin, strconv.Itoa(len(out.Groups))}
	for _, group := range out.Groups {
		fields = append(fields, group.Group, group.ProjectID, strconv.Itoa(group.Rows))
	}
	if includeMappingFacts {
		fields = append(fields, strconv.Itoa(len(exceptions)))
		sorted := append([]bepusdtimport.InvoiceMapping(nil), exceptions...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })
		for _, exception := range sorted {
			fields = append(fields, exception.ID, exception.ProjectID)
		}
	}
	outcomes := make([]string, 0, len(report.History))
	for _, row := range report.History {
		outcomes = append(outcomes, hashFields("huetix/bepusdt-archive-review-row/v1",
			row.ID, row.ProjectID, row.Fingerprint, string(row.Decision), row.Reason))
	}
	sort.Strings(outcomes)
	fields = append(fields, strconv.Itoa(len(outcomes)))
	fields = append(fields, outcomes...)
	out.ReviewSHA256 = hashFields("huetix/bepusdt-archive-review/v1", fields...)
	return out, nil
}

var (
	ErrPlan  = errors.New("archive: select only assigned, reviewed closed history")
	ErrScope = errors.New("archive: selected authority unavailable")
)

func hexID(v string, n int) bool {
	if len(v) != n || v == strings.Repeat("0", n) {
		return false
	}
	for i := range len(v) {
		b := v[i]
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
			return false
		}
	}
	return true
}

func hashFields(domain string, fields ...string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(domain + "\x00"))
	for _, s := range fields {
		_, _ = h.Write([]byte(strconv.Itoa(len(s)) + ":" + s))
	}
	return hex.EncodeToString(h.Sum(nil))
}
