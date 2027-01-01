package owner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/linkv2"
)

const (
	workspaceRateSection  = "rate_rules"
	workspaceClockSection = "clock"
)

var canonicalWorkspaceMethod = regexp.MustCompile(`^(usdt\.(bep20|erc20|trc20|ton)|usdc\.(bep20|erc20)|bsc\.bnb|ton\.gram|tron\.trx|ethereum\.eth|bitcoin\.btc|litecoin\.ltc)$`)

// These are the qualified public market observations available to Workspace.
var workspaceQuoteProviders = map[string][]string{
	"usdt.bep20":   {"dexpaprika", "coinbase", "kraken"},
	"usdc.bep20":   {"dexpaprika"},
	"bsc.bnb":      {"kraken"},
	"ton.gram":     {"coinbase"},
	"usdt.ton":     {"coinbase"},
	"usdt.trc20":   {"coinbase"},
	"usdt.erc20":   {"coinbase"},
	"usdc.erc20":   {"kraken"},
	"ethereum.eth": {"kraken"},
	"tron.trx":     {"kraken"},
	"bitcoin.btc":  {"coinbase", "kraken"},
	"litecoin.ltc": {"coinbase", "kraken"},
}

func WorkspaceProvider(source string) string {
	provider, _, _ := strings.Cut(source, "-")
	switch provider {
	case "dexpaprika", "coinbase", "kraken":
		return provider
	default:
		return ""
	}
}

func validWorkspaceProviderRule(rule WorkspaceRateRule, method string) bool {
	if rule.Mode == "inherit" || rule.Mode == "manual" {
		return rule.Primary == "" && rule.Reserve == ""
	}
	if rule.Primary == "" || rule.Primary == "auto" || rule.Primary == "off" {
		return rule.Reserve == ""
	}
	allowed := workspaceQuoteProviders[method]
	return slices.Contains(allowed, rule.Primary) && (rule.Reserve == "" || rule.Reserve != rule.Primary && slices.Contains(allowed, rule.Reserve))
}

func workspaceMarketForRule(quotes map[string]MarketRate, method, fiat string, rule WorkspaceRateRule, now time.Time) MarketRate {
	key := method
	if fiat != "USD" {
		key += "/" + fiat
	}
	if rule.Mode == "manual" || rule.Primary == "" || rule.Primary == "auto" {
		return quotes[key]
	}
	if rule.Primary == "off" {
		return MarketRate{}
	}
	primary := quotes[key+"@"+rule.Primary]
	if freshWorkspaceQuote(primary, now) || rule.Reserve == "" {
		return primary
	}
	return quotes[key+"@"+rule.Reserve]
}

func freshWorkspaceQuote(q MarketRate, now time.Time) bool {
	return q.Source != "" && !q.Observed.After(now.Add(30*time.Second)) && now.Sub(q.Observed) <= 5*time.Minute
}

var workspaceDecimal = regexp.MustCompile(`^-?(0|[1-9][0-9]{0,42})(\.[0-9]{1,36})?$`)
var workspaceTimeZone = regexp.MustCompile(`^[A-Za-z0-9_+/-]{1,64}$`)

// WorkspaceRateBounds apply only when issuing a new owner price quote.
// Stored tickets, previously issued orders and the Merchant API keep their
// original contracts. All comparisons use the unrounded source price.
type WorkspaceRateBounds struct {
	Minimum            string  `json:"minimum"`
	Maximum            string  `json:"maximum"`
	Low                string  `json:"low"`
	High               string  `json:"high"`
	MaxAdjustmentCents *uint16 `json:"max_adjustment_cents,omitempty"`
}

func (b *WorkspaceRateBounds) accepts(currency, rate, price string) bool {
	if b == nil {
		return true
	}
	if b.MaxAdjustmentCents != nil && *b.MaxAdjustmentCents > fiatamount.ManualMaxAdjustmentV2 {
		return false
	}
	unit := fiatamount.Currency(currency)
	min, minErr := fiatamount.ParseManualAmountV2(unit, b.Minimum)
	max, maxErr := fiatamount.ParseManualAmountV2(unit, b.Maximum)
	lo, loOK := rateDecimal(b.Low)
	hi, hiOK := rateDecimal(b.High)
	actual, ok := rateDecimal(rate)
	if minErr != nil || maxErr != nil || !loOK || !hiOK || !ok || lo.Sign() <= 0 || actual.Cmp(lo) < 0 || actual.Cmp(hi) > 0 {
		return false
	}
	minPrice, okMin := new(big.Rat).SetString(b.Minimum)
	maxPrice, okMax := new(big.Rat).SetString(b.Maximum)
	amount, okAmount := new(big.Rat).SetString(price)
	if !okMin || !okMax || !okAmount || minPrice.Cmp(amount) > 0 || amount.Cmp(maxPrice) > 0 {
		return false
	}
	if b.MaxAdjustmentCents == nil {
		return true
	}
	// Require both endpoints to have an issuable, rounded BSC USDT amount.
	// The half-up function is monotonic for a fixed positive rate.
	pair, err := fiatamount.ManualBSCUSDTPairV2(unit)
	if err != nil {
		return false
	}
	input := fiatamount.RateInput{Pair: pair, FiatPerAsset: rate}
	policy := fiatamount.Policy{MinFiatMinor: min.Minor(), MaxFiatMinor: max.Minor(),
		MinFiatPerAsset: b.Low, MaxFiatPerAsset: b.High, MaxAdjustmentCents: *b.MaxAdjustmentCents}
	_, loErr := fiatamount.CalculateManualV2(min, input, policy)
	_, hiErr := fiatamount.CalculateManualV2(max, input, policy)
	return loErr == nil && hiErr == nil
}

type WorkspaceRateRule struct {
	Bounds        *WorkspaceRateBounds `json:"bounds,omitempty"`
	Mode          string               `json:"mode"`
	Correction    string               `json:"correction,omitempty"`
	Value         string               `json:"value,omitempty"`
	Start         *time.Time           `json:"start,omitempty"`
	End           *time.Time           `json:"end,omitempty"`
	ProjectLocked bool                 `json:"project_locked,omitempty"`
	Primary       string               `json:"primary,omitempty"`
	Reserve       string               `json:"reserve,omitempty"`
}

type workspaceRateRecord struct {
	WorkspaceRateRule
	Revision  int64     `json:"revision"`
	ChangedAt time.Time `json:"changed_at"`
	ChangedBy string    `json:"changed_by"`
}

type workspaceRateSettings struct {
	Rules   map[string]workspaceRateRecord   `json:"rules"`
	History map[string][]workspaceRateRecord `json:"history,omitempty"`
}

type workspaceRateWrite struct {
	Revision       int64             `json:"revision"`
	GlobalRevision int64             `json:"global_revision"`
	Keys           []string          `json:"keys"`
	Rule           WorkspaceRateRule `json:"rule"`
	SkipModified   bool              `json:"skip_modified"`
}

type workspaceClockSettings struct {
	Zone      string `json:"zone"`
	Currency  string `json:"currency"`
	DateOrder string `json:"date_order"`
	Separator string `json:"separator"`
	Hour12    bool   `json:"hour12"`
	Seconds   bool   `json:"seconds"`
}

type workspaceClockWrite struct {
	Revision int64 `json:"revision"`
	workspaceClockSettings
}

type workspacePreferenceDB interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readWorkspacePreference(ctx context.Context, db workspacePreferenceDB, scope, section string, dst any) (int64, error) {
	var revision int64
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT revision,settings FROM huetix_coss.preferences WHERE scope=$1 AND section=$2`, scope, section).Scan(&revision, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return revision, json.Unmarshal(raw, dst)
}

func writeWorkspacePreference(ctx context.Context, tx *sql.Tx, scope, section string, revision int64, input any) error {
	raw, err := json.Marshal(input)
	if err != nil {
		return err
	}
	var saved int64
	return tx.QueryRowContext(ctx, `
INSERT INTO huetix_coss.preferences(scope,section,revision,settings)
VALUES($1,$2,$3,$4)
ON CONFLICT(scope,section) DO UPDATE
SET revision=excluded.revision,settings=excluded.settings,changed_at=clock_timestamp()
WHERE preferences.revision=excluded.revision-1 RETURNING revision`, scope, section, revision, string(raw)).Scan(&saved)
}

func validRateKey(key string) bool {
	method, code, ok := strings.Cut(key, "/")
	if !ok || !canonicalWorkspaceMethod.MatchString(method) {
		return false
	}
	_, ok = fiatamount.LookupManualDenominationV2(fiatamount.Currency(code))
	return ok
}

func rateDecimal(value string) (*big.Rat, bool) {
	if !workspaceDecimal.MatchString(value) {
		return nil, false
	}
	return new(big.Rat).SetString(value)
}

func validWorkspaceRule(rule WorkspaceRateRule, project bool, now time.Time) bool {
	if project && (rule.ProjectLocked || rule.Primary != "" || rule.Reserve != "") {
		return false
	}
	switch rule.Mode {
	case "inherit":
		if !project {
			return false
		}
		fallthrough
	case "auto":
		return rule.Value == "" && rule.Correction == "" && rule.Start == nil && rule.End == nil
	case "manual":
		value, ok := rateDecimal(rule.Value)
		return ok && value.Sign() > 0 && rule.Correction == "" && rule.Start != nil && rule.End != nil &&
			rule.Start.Year() > 2000 && rule.End.Year() < 2100 && rule.Start.Before(*rule.End) && now.Before(*rule.End)
	case "adjust":
		value, ok := rateDecimal(rule.Value)
		if !ok || rule.Start != nil || rule.End != nil {
			return false
		}
		switch rule.Correction {
		case "percent":
			return value.Cmp(big.NewRat(-100, 1)) > 0 && value.Cmp(big.NewRat(10000, 1)) <= 0
		case "factor":
			return value.Sign() > 0 && value.Cmp(big.NewRat(101, 1)) <= 0
		case "offset":
			return true
		}
	}
	return false
}

// WorkspaceEffectiveRate returns the exact quote for the saved rule and
// supplied market observation. A configured inactive rule returns false; the
// caller must not silently price the invoice against a different rule.
func WorkspaceEffectiveRate(rule WorkspaceRateRule, market string, now time.Time) (string, bool) {
	if rule.Mode == "manual" {
		if !validWorkspaceRule(rule, false, now) || now.Before(*rule.Start) {
			return "", false
		}
		return rule.Value, true
	}
	rate, ok := rateDecimal(market)
	if !ok || rate.Sign() <= 0 {
		return "", false
	}
	if rule.Mode == "" || rule.Mode == "auto" || rule.Mode == "inherit" {
		return market, true
	}
	if rule.Mode != "adjust" || !validWorkspaceRule(rule, false, now) {
		return "", false
	}
	change, _ := rateDecimal(rule.Value)
	scale := decimalScale(market) + decimalScale(rule.Value)
	switch rule.Correction {
	case "percent":
		rate.Mul(rate, change.Add(change, big.NewRat(100, 1)).Quo(change, big.NewRat(100, 1)))
		scale += 2
	case "factor":
		rate.Mul(rate, change)
	case "offset":
		rate.Add(rate, change)
	}
	if rate.Sign() <= 0 {
		return "", false
	}
	raw := rate.FloatString(scale)
	if scale > 0 {
		raw = strings.TrimRight(strings.TrimRight(raw, "0"), ".")
	}
	return raw, true
}

func decimalScale(raw string) int {
	_, decimal, _ := strings.Cut(raw, ".")
	return len(decimal)
}

// WorkspaceRule reads the installation/project pair overlay from a single
// database snapshot. Call with a transaction when pricing and inserting an
// invoice together so both actions observe the same revision.
func WorkspaceRule(ctx context.Context, db workspacePreferenceDB, project, method, fiat string) (WorkspaceRateRule, bool, error) {
	key := method + "/" + fiat
	if !validRateKey(key) {
		return WorkspaceRateRule{}, false, nil
	}
	var raw []byte
	err := db.QueryRowContext(ctx, `
SELECT COALESCE((SELECT settings->'rules'->$2::text FROM huetix_coss.preferences WHERE scope=$1 AND section='rate_rules'
 AND COALESCE((SELECT settings->'rules'->$2::text->'project_locked' FROM huetix_coss.preferences WHERE scope='' AND section='rate_rules'),'false')='false'),
 (SELECT settings->'rules'->$2::text FROM huetix_coss.preferences WHERE scope='' AND section='rate_rules'),'null')`, project, key).Scan(&raw)
	if err != nil {
		return WorkspaceRateRule{}, false, err
	}
	var rule *WorkspaceRateRule
	if err = json.Unmarshal(raw, &rule); err != nil || rule == nil {
		return WorkspaceRateRule{}, false, err
	}
	return *rule, true, nil
}

func (s *Service) mountRateWorkspace(g *gin.RouterGroup) {
	for _, path := range []string{"/rate-rules", "/projects/:project_id/rate-rules"} {
		g.GET(path, s.workspaceRateRules)
		g.POST(path, s.workspaceRateRules)
	}
	g.GET("/clock", s.workspaceClock)
	g.POST("/clock", s.workspaceClock)
	g.POST("/invoice-price", s.invoicePrice)
	g.POST("/projects/:project_id/invoice-price", s.invoicePrice)
	g.POST("/projects/:project_id/quote-fact", s.workspaceOrderQuote)
}

func (s *Service) workspaceOrderQuote(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	var request struct {
		Trade  string `json:"trade"`
		Method string `json:"method"`
	}
	if !decodeBounded(c, &request, 512) || !contactTrade.MatchString(request.Trade) || !canonicalWorkspaceMethod.MatchString(request.Method) {
		invalid(c)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	project := c.Param("project_id")
	var fact MarketRate
	var err error
	if request.Method == "bitcoin.btc" || request.Method == "litecoin.ltc" {
		err = s.db.QueryRowContext(ctx, `
SELECT i.rate_usd::text,i.market_source,i.observed_at
FROM huetix_utxo.invoices i JOIN huetix_m0.projects p ON p.id=i.project_id
WHERE i.project_id=$1 AND i.trade_id=$2 AND i.method=$3 AND p.owner_username=$4
  AND i.network IN ('bitcoin:main','litecoin:main')`, project, request.Trade, request.Method, s.config.Username).
			Scan(&fact.Rate, &fact.Source, &fact.Observed)
	} else {
		err = s.db.QueryRowContext(ctx, `
SELECT CASE
  WHEN o.method='usdt.bep20' THEN o.rate_usd_per_usdt
  WHEN o.method='usdc.bep20' THEN o.usdc_rate_usd_per_asset
  WHEN o.method='bsc.bnb' THEN o.bnb_rate_usd_per_asset
  WHEN o.method IN ('ton.gram','usdt.ton') THEN o.ton_rate_usd_per_asset
  WHEN o.method IN ('tron.trx','usdt.trc20') THEN o.tron_rate
  WHEN o.method IN ('ethereum.eth','usdt.erc20','usdc.erc20') THEN o.eth_rate
END::text,o.quote_source_version,o.quote_observed_at
FROM huetix_m0.orders o JOIN huetix_m0.projects p ON p.id=o.project_id
WHERE o.project_id=$1 AND o.trade_id=$2 AND o.method=$3 AND p.owner_username=$4 AND o.price_usd IS NOT NULL`,
			project, request.Trade, request.Method, s.config.Username).Scan(&fact.Rate, &fact.Source, &fact.Observed)
	}
	if errors.Is(err, sql.ErrNoRows) {
		failure(c, 404, "quote_not_found")
		return
	}
	if err != nil {
		unavailable(c)
		return
	}
	if s.workspaceAccess(c) {
		success(c, 200, fact)
	}
}

func loadRateSettings(ctx context.Context, db workspacePreferenceDB, scope string) (workspaceRateSettings, int64, error) {
	var owned workspaceRateSettings
	revision, err := readWorkspacePreference(ctx, db, scope, workspaceRateSection, &owned)
	if err != nil {
		return owned, 0, err
	}
	if owned.Rules == nil {
		owned.Rules = make(map[string]workspaceRateRecord)
	}
	if owned.History == nil {
		owned.History = make(map[string][]workspaceRateRecord)
	}
	if revision > 0 {
		return owned, revision, nil
	}

	// Import pre-existing USD estimate adjustments at first read/write. Keep
	// the historical settings row untouched for older installed consumers.
	var legacy workspacePrefs
	_, err = readWorkspacePreference(ctx, db, scope, "rates", &legacy)
	for method, bps := range legacy.Rules {
		switch method {
		case "bnb.bsc":
			method = "bsc.bnb"
		case "ton.ton":
			method = "ton.gram"
		}
		if canonicalWorkspaceMethod.MatchString(method) && bps >= -5000 && bps <= 5000 {
			ratio := big.NewRat(int64(bps), 100)
			owned.Rules[method+"/USD"] = workspaceRateRecord{WorkspaceRateRule: WorkspaceRateRule{Mode: "adjust", Correction: "percent", Value: ratio.FloatString(2)}}
		}
	}
	return owned, revision, err
}

// Keep a bounded version trail in the same CAS-protected installation or
// project record, so history and its active rule are read atomically.
func (settings workspaceRateSettings) archive(key string) {
	old, ok := settings.Rules[key]
	if !ok || old.Revision <= 0 {
		return
	}
	previous := settings.History[key]
	const historyLimit = 10
	if len(previous) >= historyLimit {
		previous = previous[len(previous)-historyLimit+1:]
	}
	settings.History[key] = append(previous, old)
}

func (s *Service) workspaceRateRules(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	ctx, scope := c.Request.Context(), c.Param("project_id")
	var changed int
	if c.Request.Method == "POST" {
		var request workspaceRateWrite
		now := time.Now().UTC()
		if !decodeBounded(c, &request, 16000) || len(request.Keys) == 0 || len(request.Keys) > 360 || !validWorkspaceRule(request.Rule, scope != "", now) {
			invalid(c)
			return
		}
		keys := make(map[string]bool, len(request.Keys))
		for _, key := range request.Keys {
			method, currency, _ := strings.Cut(key, "/")
			if b := request.Rule.Bounds; b != nil && (request.Rule.Mode != "manual" || len(request.Keys) != 1 ||
				method != "usdt.bep20" || currency == "USD" || !b.accepts(currency, request.Rule.Value, b.Minimum)) {
				invalid(c)
				return
			}
			if keys[key] || !validRateKey(key) || !validWorkspaceProviderRule(request.Rule, method) {
				invalid(c)
				return
			}
			keys[key] = true
		}
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
		if err != nil {
			unavailable(c)
			return
		}
		defer tx.Rollback()
		if scope != "" {
			var owned string
			err = tx.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 AND owner_username=$2 FOR UPDATE`, scope, s.config.Username).Scan(&owned)
			if errors.Is(err, sql.ErrNoRows) {
				missing(c)
				return
			}
			if err != nil {
				unavailable(c)
				return
			}
		}
		local, revision, err := loadRateSettings(ctx, tx, scope)
		if err != nil {
			unavailable(c)
			return
		}
		if revision != request.Revision {
			failure(c, 409, "rate_rules_changed")
			return
		}
		var global workspaceRateSettings
		if scope != "" {
			var globalRevision int64
			global, globalRevision, err = loadRateSettings(ctx, tx, "")
			if err != nil {
				unavailable(c)
				return
			}
			if globalRevision != request.GlobalRevision {
				failure(c, 409, "rate_rules_changed")
				return
			}
		}
		for key := range keys {
			_, exists := local.Rules[key]
			if request.Rule.Mode == "inherit" {
				if exists {
					local.archive(key)
					delete(local.Rules, key)
					changed++
				}
				continue
			}
			if global.Rules[key].ProjectLocked || (exists && request.SkipModified) {
				continue
			}
			rule := request.Rule
			if exists && rule.Primary == "" && (rule.Mode == "auto" || rule.Mode == "adjust") {
				rule.Primary = local.Rules[key].Primary
				rule.Reserve = local.Rules[key].Reserve
			}
			local.archive(key)
			local.Rules[key] = workspaceRateRecord{WorkspaceRateRule: rule, Revision: revision + 1, ChangedAt: now, ChangedBy: s.config.Username}
			changed++
		}
		if changed > 0 {
			if err = writeWorkspacePreference(ctx, tx, scope, workspaceRateSection, revision+1, local); err != nil {
				unavailable(c)
				return
			}
		}
		if !s.commitSetupWrite(c, tx) {
			return
		}
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	local, revision, err := loadRateSettings(ctx, tx, scope)
	if err != nil {
		unavailable(c)
		return
	}
	global, globalRevision := local, revision
	if scope != "" {
		global, globalRevision, err = loadRateSettings(ctx, tx, "")
		if err != nil {
			unavailable(c)
			return
		}
	}
	if tx.Commit() != nil {
		unavailable(c)
		return
	}
	if s.workspaceAccess(c) {
		success(c, 200, gin.H{"revision": revision, "global_revision": globalRevision, "rules": local.Rules, "defaults": global.Rules, "history": local.History, "default_history": global.History, "providers": workspaceQuoteProviders, "updated": changed})
	}
}

func (s *Service) workspaceClock(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	ctx := c.Request.Context()
	settings := workspaceClockSettings{Zone: "UTC", Currency: "USDT", DateOrder: "dmy", Separator: "."}
	revision, err := readWorkspacePreference(ctx, s.db, "", workspaceClockSection, &settings)
	if err != nil {
		unavailable(c)
		return
	}
	if c.Request.Method == "POST" {
		var request workspaceClockWrite
		if !decodeBounded(c, &request, 1600) || !validWorkspaceClock(request.workspaceClockSettings) {
			invalid(c)
			return
		}
		if request.Revision != revision {
			failure(c, 409, "clock_changed")
			return
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			unavailable(c)
			return
		}
		defer tx.Rollback()
		if writeWorkspacePreference(ctx, tx, "", workspaceClockSection, revision+1, request.workspaceClockSettings) != nil {
			unavailable(c)
			return
		}
		if !s.commitSetupWrite(c, tx) {
			return
		}
		settings, revision = request.workspaceClockSettings, revision+1
	}
	if s.installationOwner(c) {
		success(c, 200, gin.H{"revision": revision, "settings": settings})
	}
}

func validWorkspaceClock(settings workspaceClockSettings) bool {
	if !workspaceTimeZone.MatchString(settings.Zone) || settings.Zone == "Local" ||
		!oneOf(settings.DateOrder, "dmy", "mdy", "ymd") || !oneOf(settings.Separator, ".", "/", "-") {
		return false
	}
	if _, err := time.LoadLocation(settings.Zone); err != nil {
		return false
	}
	_, ok := fiatamount.LookupManualDenominationV2(fiatamount.Currency(settings.Currency))
	return ok || settings.Currency == "USDT"
}

// InvoicePrice is the public projection of a USD estimate. The owner workflow
// may add pricing provenance and a separate link ticket after authorizing it.
type InvoicePrice struct {
	Method   string `json:"method"`
	Currency string `json:"currency"`
	Amount   string `json:"amount"`
	USD      string `json:"usd"`
	Rate     string `json:"rate"`
}

var (
	ErrInvoicePriceInvalid     = errors.New("invalid invoice price")
	ErrInvoicePriceUnavailable = errors.New("invoice price unavailable")
	ErrInvoicePriceOutOfRange  = errors.New("invoice price out of range")
)

type workspaceInvoiceQuote struct {
	price               InvoicePrice
	amount              fiatamount.ManualAmountV2
	usdQuote, pairQuote MarketRate
	rule                WorkspaceRateRule
	at                  time.Time
}

// DemoInvoicePrice calculates a read-only estimate for an already authorized
// demo project. The guest router owns admission and the narrower USD limits.
func (s *Service) DemoInvoicePrice(ctx context.Context, project, method, currency, amount string) (InvoicePrice, error) {
	quote, err := s.workspaceInvoicePrice(ctx, project, method, currency, amount)
	return quote.price, err
}

func (s *Service) workspaceInvoicePrice(ctx context.Context, project, method, currency, raw string) (workspaceInvoiceQuote, error) {
	if !canonicalWorkspaceMethod.MatchString(method) {
		return workspaceInvoiceQuote{}, ErrInvoicePriceInvalid
	}
	amount, err := fiatamount.ParseManualAmountV2(fiatamount.Currency(currency), raw)
	if err != nil {
		return workspaceInvoiceQuote{}, ErrInvoicePriceInvalid
	}
	if s.config.Sources == nil || s.config.Sources.Market == nil {
		return workspaceInvoiceQuote{}, errors.New("workspace market unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 9*time.Second)
	defer cancel()
	var quotes map[string]MarketRate
	if invoiceMarket := s.config.Sources.InvoiceMarket; invoiceMarket != nil {
		quotes = invoiceMarket(ctx, method, currency)
	} else {
		quotes = s.config.Sources.Market(ctx)
	}
	usdQuote := quotes[method]
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return workspaceInvoiceQuote{}, err
	}
	defer tx.Rollback()
	global, _, err := loadRateSettings(ctx, tx, "")
	if err != nil {
		return workspaceInvoiceQuote{}, err
	}
	key := method + "/" + currency
	selected := global.Rules[key]
	if project != "" && !selected.ProjectLocked {
		local, _, err := loadRateSettings(ctx, tx, project)
		if err != nil {
			return workspaceInvoiceQuote{}, err
		}
		if override, ok := local.Rules[key]; ok {
			if override.Mode == "auto" || override.Mode == "adjust" {
				override.Primary = selected.Primary
				override.Reserve = selected.Reserve
			}
			selected = override
		}
	}
	if err = tx.Commit(); err != nil {
		return workspaceInvoiceQuote{}, err
	}
	now := time.Now().UTC()
	pairQuote := workspaceMarketForRule(quotes, method, currency, selected.WorkspaceRateRule, now)
	if !freshWorkspaceQuote(usdQuote, now) || (selected.Mode != "manual" && !freshWorkspaceQuote(pairQuote, now)) {
		return workspaceInvoiceQuote{}, ErrInvoicePriceUnavailable
	}
	rate, ok := WorkspaceEffectiveRate(selected.WorkspaceRateRule, pairQuote.Rate, now)
	usd, valid := rateDecimal(usdQuote.Rate)
	divisor, positive := new(big.Rat).SetString(rate)
	if !ok || !valid || !positive || usd.Sign() <= 0 || divisor.Sign() <= 0 {
		return workspaceInvoiceQuote{}, ErrInvoicePriceUnavailable
	}
	if !selected.Bounds.accepts(currency, rate, amount.Decimal()) {
		return workspaceInvoiceQuote{}, ErrInvoicePriceOutOfRange
	}
	original, _ := new(big.Rat).SetString(amount.Decimal())
	// Cross through the selected asset. Round only once to USD cents.
	price := original.Mul(original, usd).Quo(original, divisor).FloatString(2)
	if _, err := fiatamount.ParseManualAmountV2(fiatamount.USD, price); err != nil {
		return workspaceInvoiceQuote{}, ErrInvoicePriceOutOfRange
	}
	return workspaceInvoiceQuote{
		price:  InvoicePrice{Method: method, Currency: currency, Amount: amount.Decimal(), USD: price, Rate: rate},
		amount: amount, usdQuote: usdQuote, pairQuote: pairQuote, rule: selected.WorkspaceRateRule, at: now,
	}, nil
}

// invoicePrice is an explicit pricing aid for owner-created USD invoices.
// The merchant reviews the rounded USD price before issuing a new invoice.
// Neither the provider quote nor an existing reservation can be overridden.
func (s *Service) invoicePrice(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	var input struct {
		Method   string `json:"method"`
		Currency string `json:"currency"`
		Amount   string `json:"amount"`
		ForLink  bool   `json:"for_link"`
	}
	if !decodeBounded(c, &input, 512) {
		invalid(c)
		return
	}
	scope := c.Param("project_id")
	quote, err := s.workspaceInvoicePrice(c.Request.Context(), scope, input.Method, input.Currency, input.Amount)
	switch {
	case errors.Is(err, ErrInvoicePriceInvalid):
		invalid(c)
		return
	case errors.Is(err, ErrInvoicePriceUnavailable):
		failure(c, 409, "price_unavailable")
		return
	case errors.Is(err, ErrInvoicePriceOutOfRange):
		failure(c, 409, "price_out_of_range")
		return
	case err != nil:
		unavailable(c)
		return
	}
	if !s.workspaceAccess(c) {
		return
	}
	price, amount, selected := quote.price, quote.amount, quote.rule
	usdQuote, pairQuote, now := quote.usdQuote, quote.pairQuote, quote.at
	response := gin.H{"usd": price.USD, "rate": price.Rate, "market": usdQuote, "pair_market": pairQuote,
		"currency": price.Currency, "method": price.Method, "amount": price.Amount}
	if selected.Bounds != nil {
		response["bounds"] = selected.Bounds
	}
	if input.ForLink {
		observed := usdQuote.Observed
		expires := minQuoteTime(now.Add(linkQuoteLifetime), observed.Add(linkQuoteLifetime))
		source := usdQuote.Source
		if selected.Mode == "manual" {
			expires = minQuoteTime(expires, *selected.End)
			source = "manual-rule+" + source
		} else {
			observed = minQuoteTime(observed, pairQuote.Observed)
			expires = minQuoteTime(expires, observed.Add(linkQuoteLifetime))
			if pairQuote.Source != usdQuote.Source {
				source = pairQuote.Source + "+" + source
			}
		}
		quote := linkv2.Quote{
			Currency: price.Currency, Amount: price.Amount, Minor: amount.Minor(), Scale: int(amount.Scale()),
			Rate: price.Rate, Method: price.Method, USD: price.USD, USDPrice: usdQuote.Rate, Source: source,
			Observed: observed.UTC().Format(time.RFC3339Nano),
		}
		if selected.Bounds != nil && selected.Bounds.MaxAdjustmentCents != nil {
			quote.Method = linkv2.ManualBSCMethod
			quote.MaxAdjustmentCents = selected.Bounds.MaxAdjustmentCents
		}
		ticket, err := s.signLinkQuote(scope, quote, now, expires)
		if err != nil {
			failure(c, 409, "price_unavailable")
			return
		}
		response["ticket"] = ticket
	}
	success(c, 200, response)
}

func minQuoteTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
