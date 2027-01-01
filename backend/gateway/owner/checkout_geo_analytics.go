package owner

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/checkoutgeo"
)

const checkoutCountryAnalyticsV1Path = "/api/admin/projects/:project_id/checkout-analytics/country"

var (
	errCheckoutCountryAnalytics = errors.New("checkout country analytics selection refused")
	checkoutCountryCode         = regexp.MustCompile(`^(?:[A-Z]{2}|unknown)$`)
)

// CheckoutCountryAnalyticsV1Selection is a trusted, explicit installation
// selection. A nil Reader with a zero installation is a status-only OFF
// selection, not a request to discover a database or a proxy. A nonnil
// scoped reader does not prove that capture is currently enabled.
type CheckoutCountryAnalyticsV1Selection struct {
	ProjectID    string
	Installation [16]byte
	Reader       *checkoutgeo.ClosedReader
}

// MountCheckoutCountryAnalyticsV1 adds only a protected owner read on a
// deliberately selected owner engine. Plain Service.Mount leaves it absent.
// It changes neither the payment/checkout listener nor the existing /report
// and /checkout-analytics formats, and never activates buyer collection.
func (s *Service) MountCheckoutCountryAnalyticsV1(engine *gin.Engine, selection CheckoutCountryAnalyticsV1Selection) error {
	if s == nil || s.generation != nil || s.db == nil || engine == nil || !projectPattern.MatchString(selection.ProjectID) ||
		(selection.Reader == nil) != (selection.Installation == [16]byte{}) ||
		(selection.Reader != nil && !selection.Reader.MatchesScope(selection.Installation, selection.ProjectID)) {
		return errCheckoutCountryAnalytics
	}
	for _, route := range engine.Routes() {
		if route.Method == http.MethodGet && route.Path == checkoutCountryAnalyticsV1Path {
			return errCheckoutCountryAnalytics
		}
	}
	engine.GET(checkoutCountryAnalyticsV1Path, noStore, s.RequireOwner, func(c *gin.Context) {
		merchantReportAdmission(c, func(c *gin.Context) {
			s.checkoutCountryAnalyticsV1(c, selection)
		})
	})
	return nil
}

type checkoutCountryFilters struct {
	week    time.Time
	asset   string
	country string // filter a released result; never query a country subgroup in SQL
}

func parseCheckoutCountryFilters(query string) (checkoutCountryFilters, bool) {
	return parseCountryFilters(query, false)
}

func parseCountryFilters(query string, utxo bool) (checkoutCountryFilters, bool) {
	var zero checkoutCountryFilters
	if len(query) == 0 || len(query) > 96 {
		return zero, false
	}
	p, err := url.ParseQuery(query)
	if err != nil || len(p) < 2 || len(p) > 3 || len(p["week"]) != 1 || len(p["asset"]) != 1 ||
		(len(p) == 3 && len(p["country"]) != 1) {
		return zero, false
	}
	weekText := p.Get("week")
	week, err := time.Parse(time.DateOnly, weekText)
	if err != nil || week.Format(time.DateOnly) != weekText || week.Weekday() != time.Monday ||
		week.Year() < 2020 || week.Year() > 9998 {
		return zero, false
	}
	asset := p.Get("asset")
	switch asset {
	case "USDT", "USDC", "BNB", "GRAM", "TRX", "ETH":
	case "BTC", "LTC":
		if !utxo {
			return zero, false
		}
	default:
		return zero, false
	}
	country := p.Get("country")
	if len(p) == 3 && !checkoutCountryCode.MatchString(country) {
		return zero, false
	}
	return checkoutCountryFilters{week: week, asset: asset, country: country}, true
}

type checkoutCountryCellV1 struct {
	Country               string `json:"country"`
	CheckoutReadyInvoices int64  `json:"checkout_ready_invoices"`
	BookedInvoices        int64  `json:"booked_invoices"`
}

// These values describe only this reader's capabilities. A future setup
// screen may pair installation and project opt-in for coarse country (no
// stored IP). Pseudonym consent and policy must be independent, scoped to
// one project and epoch, with no browser fingerprint or cross-store link.
// No settings writes or active-capture assertion are provided by this leaf.
type checkoutCountrySettingsV1 struct {
	IPCountryCapture    string `json:"ip_country_capture"`
	RawIPPersistence    string `json:"raw_ip_persistence"`
	FirstPartyPseudonym string `json:"first_party_pseudonym"`
	BrowserFingerprint  string `json:"browser_fingerprint"`
	Writable            bool   `json:"writable"`
}

type checkoutCountryDataV1 struct {
	Week           string                    `json:"week"`
	Asset          string                    `json:"asset"`
	CountryFilter  *string                   `json:"country_filter"`
	State          string                    `json:"state"`
	CohortBasis    string                    `json:"cohort_basis"`
	SnapshotAt     *string                   `json:"snapshot_at"`
	EvidenceCutoff *string                   `json:"evidence_cutoff"`
	Cells          []checkoutCountryCellV1   `json:"cells"`
	Settings       checkoutCountrySettingsV1 `json:"settings"`
}

func (s *Service) checkoutCountryAnalyticsV1(c *gin.Context, selection CheckoutCountryAnalyticsV1Selection) {
	if !s.ownsProject(c) {
		return
	}
	filters, ok := parseCheckoutCountryFilters(c.Request.URL.RawQuery)
	if !ok {
		invalid(c)
		return
	}
	ctx, project := c.Request.Context(), c.Param("project_id")
	active := project == selection.ProjectID && selection.Reader != nil
	data := checkoutCountryResponse(filters, active)
	var err error
	if active {
		key := checkoutgeo.CohortKey{Installation: selection.Installation, ProjectID: project,
			WeekUTC: filters.week, Asset: filters.asset}
		data, err = readCheckoutCountryResponse(ctx, filters, key, selection.Reader.ReadClosed)
	}
	if err == nil {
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
	c.Header(checkoutAnalyticsProjectHeader, project)
	success(c, http.StatusOK, data)
}

func checkoutCountryResponse(filters checkoutCountryFilters, selected bool) checkoutCountryDataV1 {
	state := "off"
	if selected {
		state = "unknown"
	}
	data := checkoutCountryDataV1{
		Week: filters.week.Format(time.DateOnly), Asset: filters.asset, State: state, CohortBasis: "invoice_created_at_utc",
		Settings: checkoutCountrySettingsV1{
			IPCountryCapture: state, RawIPPersistence: "not_supported", FirstPartyPseudonym: "off",
			BrowserFingerprint: "not_supported", Writable: false,
		},
	}
	if filters.country != "" {
		data.CountryFilter = &filters.country
	}
	return data
}

type checkoutFrozenReadV1 func(context.Context, checkoutgeo.CohortKey) (checkoutgeo.Publication, bool, error)

func readCheckoutCountryResponse(ctx context.Context, filters checkoutCountryFilters, key checkoutgeo.CohortKey,
	read checkoutFrozenReadV1,
) (checkoutCountryDataV1, error) {
	data := checkoutCountryResponse(filters, true)
	pub, found, err := read(ctx, key)
	if err != nil || !found {
		return data, err
	}
	// This leaf accepts a single frozen asset/week in an exact project and
	// installation. No totals of omitted countries, dynamically recalculated
	// cohorts or financial-only views are part of the public projection.
	if pub.Key.Installation != key.Installation || pub.Key.ProjectID != key.ProjectID ||
		!pub.Key.WeekUTC.Equal(key.WeekUTC) || pub.Key.Asset != key.Asset ||
		pub.Cutoff.IsZero() || pub.SnapshotAt.IsZero() || pub.SnapshotAt.Before(pub.Cutoff) {
		return data, errCheckoutCountryAnalytics
	}
	switch pub.State {
	case checkoutgeo.NotPublished:
		if pub.Cells != nil {
			return data, errCheckoutCountryAnalytics
		}
		// Never distinguish a held small cell from incomplete evidence.
		data.State = "not_published"
		return data, nil
	case checkoutgeo.Published:
		if pub.Cells == nil {
			return data, errCheckoutCountryAnalytics
		}
	default:
		return data, errCheckoutCountryAnalytics
	}
	if len(pub.Cells) > 250 {
		return data, errCheckoutCountryAnalytics
	}
	cells := make([]checkoutCountryCellV1, 0, len(pub.Cells))
	previous := ""
	for _, row := range pub.Cells {
		country := string(row.Country)
		if !checkoutCountryCode.MatchString(country) || country <= previous || row.Booked < checkoutgeo.MinimumPerOutcome ||
			row.Eligible < row.Booked || row.Eligible-row.Booked < checkoutgeo.MinimumPerOutcome {
			return data, errCheckoutCountryAnalytics
		}
		previous = country
		// Filter the already qualified full snapshot, never a hidden cell.
		if filters.country == "" || country == filters.country {
			cells = append(cells, checkoutCountryCellV1{country, row.Eligible, row.Booked})
		}
	}
	asOf, cutoff := pub.SnapshotAt.UTC().Format(time.RFC3339Nano), pub.Cutoff.UTC().Format(time.RFC3339Nano)
	data.State, data.Cells, data.SnapshotAt, data.EvidenceCutoff = "available", cells, &asOf, &cutoff
	return data, nil
}
