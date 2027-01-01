// Package bepusdtimport plans an offline, history-only migration. It has no
// starter, database handle, filesystem or network dependency. A preview is
// neither an authority to write nor evidence of an executed import.
package bepusdtimport

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"
)

const SourceProfile = "bepusdt-main-8a91be6a-projection-v1"
const maxRows = 10000

// SQLiteUnassignedGroup is an informational label, not a selectable shop.
const SQLiteUnassignedGroup = "__unassigned__"

var ErrInvalid = errors.New("bepusdt import preview: invalid or unsupported projection")

// Snapshot is populated by a separate allow-listed operator projection, not a
// database dump, a browser response or a JSON input to an HTTP endpoint. Origin
// is a stable random 32-hex installation label, not a name, URL or credential.
// The source DB has no shop column: Group labels are explicit operator choices.
type Snapshot struct {
	Profile, Origin string
	Orders          []Order
	Wallets         []Wallet
	TimeoutSeconds  string
	RateSuggestions []RateSuggestion
}

// Only historical order facts needed for the preview are accepted. The source
// callback URL, attempted callback, payer, fingerprint, API credentials and
// private keys have no input fields. Original and AssetAmount are the legacy
// wire names for the last-stored source money and amount.
type Order struct {
	Group, TradeID, ExternalID, Method, Fiat, Original, AssetAmount string
	Status                                                          int // exact bep_order status, not a Huetix status
	Created, Expires                                                time.Time
}

type Wallet struct {
	Group, Method, Recipient string
	Enabled                  bool // never enables a Huetix wallet
}
type RateSuggestion struct{ Method, Fiat, Syntax string }
type Mapping struct{ Group, ProjectID string }

// InvoiceMapping replaces a group assignment for one admitted source invoice.
// An empty ProjectID excludes that invoice.
type InvoiceMapping struct {
	ID        string `json:"id"`
	ProjectID string `json:"project"`
}

type PriorHistory struct {
	ID, Fingerprint, ProjectID string
}

type TargetWallet struct{ ProjectID, Network, Recipient string }
type TargetReference struct{ ProjectID, ExternalID string }

type Target struct {
	Projects       []string
	History        []PriorHistory
	Wallets        []TargetWallet
	LiveReferences []TargetReference
}

type Decision string

const (
	ProposeHistory  Decision = "historical_only"
	AlreadyRecorded Decision = "already_recorded"
	HandoffRequired Decision = "pending_old_system"
	ReviewRequired  Decision = "review_required"
	PublicCandidate Decision = "unverified_public_candidate"
	AlreadyMapped   Decision = "public_address_already_mapped"
)

type HistoryItem struct {
	ID, Fingerprint, ProjectID string
	Decision                   Decision
	Reason                     string
	SourceGroup                string `json:"source_group,omitempty"`
	Mappable                   bool   `json:"mappable,omitempty"`
	LegacyState, Fiat          string
	// The Go names preserve the offline archive handoff. Both amounts are
	// last-stored source values, not issuance or verified received amounts.
	Original    string `json:"last_stored_source_fiat"`
	AssetAmount string `json:"last_stored_source_asset"`
	Created     time.Time
}
type WalletItem struct {
	ID, ProjectID, Network string
	Decision               Decision
	Reason                 string
}
type CurrencyTotal struct {
	ProjectID, Fiat                   string
	SourceRows                        int    `json:"source_rows"`
	LegacyReportedPaidRows            int    `json:"legacy_reported_paid_rows"`
	SourceFiatTotal                   string `json:"last_stored_source_fiat_total"`
	LegacyReportedPaidSourceFiatTotal string `json:"last_stored_source_fiat_legacy_reported_paid_total"`
}
type SettingItem struct{ Kind, Method, Fiat, Suggestion string }

// No archival source amount is an independently verified receipt. In
// particular, the old address-locked flow can overwrite both money and amount.
const StoredSourceAmountBasis = "last_stored_source_unverified"

type Report struct {
	SourceAmountBasis                 string `json:"source_amount_basis"`
	Profile                           string
	SourceOrderRows, SourceWalletRows int
	History                           []HistoryItem
	Wallets                           []WalletItem
	Totals                            []CurrencyTotal
	Settings                          []SettingItem
}

type methodSpec struct {
	network   string
	precision int
}

func method(s string) (methodSpec, bool) {
	switch s {
	case "usdt.bep20", "usdc.bep20", "bsc.bnb":
		return methodSpec{"eip155:56", 18}, true
	case "usdt.erc20", "usdc.erc20":
		return methodSpec{"eip155:1", 6}, true
	case "ethereum.eth":
		return methodSpec{"eip155:1", 18}, true
	case "tron.trx", "usdt.trc20":
		return methodSpec{"tron:mainnet", 6}, true
	case "usdt.ton":
		return methodSpec{"ton:mainnet", 6}, true
	case "ton.gram":
		return methodSpec{"ton:mainnet", 9}, true
	default:
		return methodSpec{}, false // includes deprecated usdc.trc20
	}
}
func fiatPlaces(s string) (int, bool) {
	switch s {
	case "CNY", "USD", "EUR", "GBP":
		return 2, true
	case "JPY":
		return 0, true
	default:
		return 0, false
	}
}
func asciiID(s string, limit int) bool {
	if len(s) == 0 || len(s) > limit {
		return false
	}
	for _, c := range []byte(s) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c == ':') {
			return false
		}
	}
	return true
}
func lowerHex(s string, digits int) bool {
	if len(s) != digits {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func projectID(s string) bool {
	return len(s) == 36 && strings.HasPrefix(s, "prj_") && lowerHex(s[4:], 32)
}
func exactPrice(s string, scale int, positive bool) (string, string, bool) {
	if len(s) == 0 || len(s) > 50 {
		return "", "", false
	}
	a, b, dot := strings.Cut(s, ".")
	if len(a) == 0 || len(a) > 29 || (len(a) > 1 && a[0] == '0') || (dot && (len(b) == 0 || len(b) > 18)) {
		return "", "", false
	}
	for _, c := range []byte(a + b) {
		if c < '0' || c > '9' {
			return "", "", false
		}
	}
	if len(b) > scale {
		if strings.ContainsAny(b[scale:], "123456789") {
			return "", "", false
		}
		b = b[:scale]
	}
	b += strings.Repeat("0", scale-len(b))
	minor := strings.TrimLeft(a+b, "0")
	if minor == "" {
		if positive {
			return "", "", false
		}
		minor = "0"
	}
	if scale != 0 {
		a += "." + b
	}
	return a, minor, true
}
func displayMinor(minor string, scale int) string {
	if scale == 0 {
		return minor
	}
	if len(minor) <= scale {
		minor = strings.Repeat("0", scale+1-len(minor)) + minor
	}
	i := len(minor) - scale
	return minor[:i] + "." + minor[i:]
}
func hashFields(domain string, fields ...string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(domain + "\x00"))
	for _, v := range fields {
		_, _ = h.Write([]byte(strconv.Itoa(len(v)) + ":" + v))
	}
	return hex.EncodeToString(h.Sum(nil))
}
func legacyState(v int) string {
	switch v {
	case 1:
		return "waiting"
	case 2:
		return "recorded_paid"
	case 3:
		return "expired"
	case 4:
		return "cancelled"
	case 5:
		return "confirming"
	case 6:
		return "failed"
	default:
		return ""
	}
}
func validTime(t time.Time) bool {
	_, offset := t.Zone()
	return !t.IsZero() && offset == 0 && t.Year() >= 1970 && t.Year() <= 9999
}

type normalizedOrder struct {
	item          HistoryItem
	minor, refKey string
	active, valid bool
}

func normalizeOrder(origin, project string, o Order) normalizedOrder {
	item := HistoryItem{ProjectID: project, Decision: ReviewRequired}
	if !asciiID(o.TradeID, 128) {
		item.Reason = "invalid_source_trade"
		return normalizedOrder{item: item}
	}
	item.ID = orderHistoryID(origin, o)
	item.SourceGroup = o.Group
	if !asciiID(o.ExternalID, 128) {
		item.Reason = "invalid_source_reference"
		return normalizedOrder{item: item}
	}
	state := legacyState(o.Status)
	if state == "" {
		item.Reason = "unknown_legacy_status"
		return normalizedOrder{item: item}
	}
	scale, known := fiatPlaces(o.Fiat)
	if !known {
		item.Reason = "unsupported_source_currency"
		return normalizedOrder{item: item}
	}
	money, minor, ok := exactPrice(o.Original, scale, true)
	if !ok {
		item.Reason = "invalid_source_fiat_amount"
		return normalizedOrder{item: item}
	}
	if !validTime(o.Created) || !validTime(o.Expires) || !o.Expires.After(o.Created) {
		item.Reason = "invalid_or_unzoned_time"
		return normalizedOrder{item: item}
	}
	asset := ""
	if m, known := method(o.Method); known {
		var valid bool
		asset, _, valid = exactPrice(o.AssetAmount, m.precision, state == "recorded_paid")
		if !valid {
			item.Reason = "invalid_asset_amount"
			return normalizedOrder{item: item}
		}
	} else if o.Method != "" || state == "recorded_paid" || state == "confirming" || (o.AssetAmount != "" && o.AssetAmount != "0" && o.AssetAmount != "0.00") {
		item.Reason = "unsupported_legacy_method"
		return normalizedOrder{item: item}
	}
	c, e := o.Created.UTC(), o.Expires.UTC()
	item.LegacyState, item.Fiat, item.Original, item.AssetAmount, item.Created = state, o.Fiat, money, asset, c
	active := state == "waiting" || state == "confirming"
	item.Mappable = !active && o.Group != SQLiteUnassignedGroup && asciiID(o.Group, 64)
	if project == "" {
		item.Reason = "unmapped_shop"
		if active {
			item.Decision, item.Reason = HandoffRequired, "finish_or_reconcile_in_old_system"
		}
		return normalizedOrder{item: item}
	}
	item.Fingerprint = hashFields("bepusdt/history-content/v1", item.ID, project, o.ExternalID, o.Method, o.Fiat, money, asset,
		state, c.Format(time.RFC3339Nano), e.Format(time.RFC3339Nano))
	item.Decision, item.Reason = ProposeHistory, "not_a_financial_effect"
	if active {
		item.Decision, item.Reason = HandoffRequired, "finish_or_reconcile_in_old_system"
	}
	return normalizedOrder{item: item, minor: minor, refKey: hashFields("bepusdt/merchant-ref/v1", project, o.ExternalID), active: active, valid: true}
}

type totals struct {
	result    CurrencyTotal
	scale     int
	sum, paid big.Int
}

func orderedHistory(snapshot Snapshot, resolve func(Order) string, prior map[string]PriorHistory, liveRefs map[string]bool, includeMappingFacts bool) ([]HistoryItem, []CurrencyTotal) {
	byID := make(map[string][]normalizedOrder)
	drops := make([]HistoryItem, 0)
	for _, o := range snapshot.Orders {
		item := normalizeOrder(snapshot.Origin, resolve(o), o)
		if !includeMappingFacts && item.item.ID != "" && item.item.ProjectID == "" {
			item = normalizedOrder{item: HistoryItem{ID: item.item.ID, Decision: ReviewRequired, Reason: "unmapped_shop"}}
		}
		if !includeMappingFacts {
			item.item.SourceGroup, item.item.Mappable = "", false
		}
		if item.item.ID == "" {
			drops = append(drops, item.item)
			continue
		}
		byID[item.item.ID] = append(byID[item.item.ID], item)
	}
	out := make([]HistoryItem, 0, len(byID)+len(drops))
	byRef := make(map[string]int)
	sums := make(map[string]*totals)
	for _, candidates := range byID {
		first := candidates[0]
		conflict := false
		for _, x := range candidates[1:] {
			if !first.valid || !x.valid || first.item.Fingerprint != x.item.Fingerprint {
				conflict = true
				break
			}
		}
		if conflict {
			out = append(out, HistoryItem{ID: first.item.ID, Decision: ReviewRequired, Reason: "same_trade_id_conflicting_rows"})
			continue
		}
		if first.valid {
			byRef[first.refKey]++
		}
	}
	for _, candidates := range byID {
		n := candidates[0]
		if len(candidates) > 1 {
			n.item.Mappable = false
			different := false
			for _, x := range candidates[1:] {
				if !n.valid || !x.valid || n.item.Fingerprint != x.item.Fingerprint {
					different = true
					break
				}
			}
			if different {
				continue
			}
		}
		if n.valid {
			stored, known := prior[n.item.ID]
			switch {
			case known && (stored.ProjectID != n.item.ProjectID || stored.Fingerprint != n.item.Fingerprint):
				n.item.Decision, n.item.Reason = ReviewRequired, "prior_snapshot_conflict"
			case byRef[n.refKey] > 1:
				n.item.Decision, n.item.Reason = ReviewRequired, "merchant_reference_reused"
			case liveRefs[n.refKey] && !known:
				n.item.Decision, n.item.Reason = ReviewRequired, "live_target_reference_exists"
			case known && !n.active:
				n.item.Decision, n.item.Reason = AlreadyRecorded, "same_archive_fingerprint"
			}
			// Totals explicitly describe unambiguous rows in the source, not
			// balances, new credits or the number of rows to import now.
			if n.item.Decision != ReviewRequired {
				k := n.item.ProjectID + ":" + n.item.Fiat
				t := sums[k]
				if t == nil {
					scale, _ := fiatPlaces(n.item.Fiat)
					t = &totals{result: CurrencyTotal{ProjectID: n.item.ProjectID, Fiat: n.item.Fiat}, scale: scale}
					sums[k] = t
				}
				v, _ := new(big.Int).SetString(n.minor, 10)
				t.result.SourceRows++
				t.sum.Add(&t.sum, v)
				if n.item.LegacyState == "recorded_paid" {
					t.result.LegacyReportedPaidRows++
					t.paid.Add(&t.paid, v)
				}
			}
		}
		out = append(out, n.item)
	}
	out = append(out, drops...)
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID || out[i].ID == out[j].ID && out[i].ProjectID < out[j].ProjectID
	})
	buckets := make([]CurrencyTotal, 0, len(sums))
	for _, v := range sums {
		v.result.SourceFiatTotal = displayMinor(v.sum.String(), v.scale)
		v.result.LegacyReportedPaidSourceFiatTotal = displayMinor(v.paid.String(), v.scale)
		buckets = append(buckets, v.result)
	}
	sort.Slice(buckets, func(i, j int) bool {
		return buckets[i].ProjectID < buckets[j].ProjectID || buckets[i].ProjectID == buckets[j].ProjectID && buckets[i].Fiat < buckets[j].Fiat
	})
	return out, buckets
}

func publicKey(network, value string) (string, bool) {
	switch network {
	case "eip155:56", "eip155:1":
		if len(value) != 42 || !strings.HasPrefix(value, "0x") {
			return "", false
		}
		h := strings.ToLower(value[2:])
		return h, lowerHex(h, 40) && h != strings.Repeat("0", 40)
	case "ton:mainnet":
		if len(value) != 48 {
			return "", false
		}
		raw, err := base64.RawURLEncoding.Strict().DecodeString(value)
		if err != nil || len(raw) != 36 || (raw[0] != 0x11 && raw[0] != 0x51) || raw[1] != 0 {
			return "", false
		}
		var crc uint16
		for _, c := range raw[:34] {
			crc ^= uint16(c) << 8
			for range 8 {
				if crc&0x8000 != 0 {
					crc = (crc << 1) ^ 0x1021
				} else {
					crc <<= 1
				}
			}
		}
		key := hex.EncodeToString(raw[2:34])
		return key, crc == binary.BigEndian.Uint16(raw[34:]) && key != strings.Repeat("0", 64)
	case "tron:mainnet":
		if len(value) != 34 || value[0] != 'T' {
			return "", false
		}
		const alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"
		n, base := new(big.Int), big.NewInt(58)
		for i := range len(value) {
			pos := strings.IndexByte(alphabet, value[i])
			if pos < 0 {
				return "", false
			}
			n.Mul(n, base).Add(n, big.NewInt(int64(pos)))
		}
		raw := n.Bytes()
		if len(raw) != 25 || raw[0] != 0x41 {
			return "", false
		}
		first := sha256.Sum256(raw[:21])
		second := sha256.Sum256(first[:])
		key := hex.EncodeToString(raw[1:21])
		return key, string(second[:4]) == string(raw[21:]) && key != strings.Repeat("0", 40)
	default:
		return "", false
	}
}
func walletPreview(snapshot Snapshot, assignments map[string]string, target map[string]TargetWallet) []WalletItem {
	type candidate struct {
		item    WalletItem
		enabled bool
	}
	candidates := make(map[string]candidate)
	owners := make(map[string]map[string]bool)
	perScope := make(map[string]int)
	targetScope := make(map[string]bool)
	for _, w := range target {
		targetScope[w.ProjectID+":"+w.Network] = true
	}
	for _, w := range snapshot.Wallets {
		group, safeMethod := w.Group, w.Method
		if !asciiID(group, 64) {
			group = ""
		}
		if !asciiID(safeMethod, 32) {
			safeMethod = "unknown"
		}
		project := assignments[group]
		m, known := method(w.Method)
		r := WalletItem{ProjectID: project, Network: m.network, Decision: ReviewRequired}
		if !known {
			r.Reason = "unsupported_legacy_method"
			r.ID = hashFields("bepusdt/wallet-issue/v1", snapshot.Origin, project, safeMethod)
		} else if project == "" {
			r.Reason = "unmapped_shop"
			r.ID = hashFields("bepusdt/wallet-issue/v1", snapshot.Origin, m.network, group)
		} else if k, ok := publicKey(m.network, w.Recipient); ok {
			key := m.network + ":" + k
			r.ID = hashFields("bepusdt/wallet-preview/v1", snapshot.Origin, project, key)
			if owners[key] == nil {
				owners[key] = make(map[string]bool)
			}
			owners[key][project] = true
			if _, exists := candidates[r.ID]; !exists {
				perScope[project+":"+m.network]++
			}
			targetRef, exists := target[key]
			switch {
			case exists && targetRef.ProjectID != project:
				r.Reason = "public_address_owned_by_other_project"
			case exists:
				r.Decision, r.Reason = AlreadyMapped, "same_public_candidate"
			default:
				r.Decision, r.Reason = PublicCandidate, "qualification_and_activation_required"
			}
			old, exists := candidates[r.ID]
			if !exists || w.Enabled && !old.enabled {
				candidates[r.ID] = candidate{r, w.Enabled}
			}
			continue
		} else {
			r.Reason = "invalid_public_address"
			r.ID = hashFields("bepusdt/wallet-issue/v1", snapshot.Origin, project, m.network, safeMethod)
		}
		candidates[r.ID] = candidate{r, w.Enabled}
	}
	blocked := make(map[string]bool)
	for key, projects := range owners {
		if len(projects) < 2 {
			continue
		}
		for project := range projects {
			blocked[hashFields("bepusdt/wallet-preview/v1", snapshot.Origin, project, key)] = true
		}
	}
	out := make([]WalletItem, 0, len(candidates))
	for _, c := range candidates {
		r := c.item
		switch {
		case blocked[r.ID]:
			r.Decision, r.Reason = ReviewRequired, "public_address_conflicting_shop_maps"
		case r.Decision == PublicCandidate && !c.enabled:
			r.Decision, r.Reason = ReviewRequired, "legacy_address_disabled"
		case r.Decision == PublicCandidate && targetScope[r.ProjectID+":"+r.Network]:
			r.Decision, r.Reason = ReviewRequired, "target_has_other_public_address"
		case r.Decision == PublicCandidate && perScope[r.ProjectID+":"+r.Network] > 1:
			r.Decision, r.Reason = ReviewRequired, "choose_one_public_address"
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
func settingPreview(s Snapshot) []SettingItem {
	out := []SettingItem{}
	if s.TimeoutSeconds != "" {
		p := "review_original_timeout_nontransferable"
		if s.TimeoutSeconds == "1200" {
			p = "matches_stock_20_minutes_no_change"
		}
		out = append(out, SettingItem{Kind: "payment_timeout", Suggestion: p})
	}
	for _, r := range s.RateSuggestions {
		m, mOK := method(r.Method)
		_, fiatOK := fiatPlaces(r.Fiat)
		x := SettingItem{Kind: "exchange_rate", Suggestion: "incompatible_legacy_rate"}
		if mOK {
			x.Method = r.Method
		}
		if fiatOK {
			x.Fiat = r.Fiat
		}
		if mOK && fiatOK && len(r.Syntax) <= 32 {
			if _, _, ok := exactPrice(r.Syntax, 18, true); ok && m.precision > 0 {
				x.Suggestion = "review_fixed_rate_manually"
			}
		}
		out = append(out, x)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.Kind+"|"+a.Method+"|"+a.Fiat+"|"+a.Suggestion < b.Kind+"|"+b.Method+"|"+b.Fiat+"|"+b.Suggestion
	})
	return out
}

// Preview stages nothing. Use a trusted fresh target inventory on each run.
// Reusing an origin must mean the same source installation, not a clone or
// a new mapping guessed from an address or callback. Only a future archive
// writer may record PriorHistory, after atomic conflict checks.
func Preview(source Snapshot, mappings []Mapping, target Target) (Report, error) {
	return preview(source, mappings, nil, target, false)
}

// InvoiceDestination validates the entire exception set against the source
// and authorized projects. Duplicated trade IDs can only use group mapping,
// so an exception cannot remove conflicting source rows from the review.
func InvoiceDestination(source Snapshot, mappings []Mapping, exceptions []InvoiceMapping, projects []string) (func(Order) string, error) {
	owned := map[string]bool{}
	for _, id := range projects {
		owned[id] = true
	}
	groups := map[string]string{}
	for _, mapping := range mappings {
		if mapping.Group == SQLiteUnassignedGroup || !asciiID(mapping.Group, 64) || !owned[mapping.ProjectID] || groups[mapping.Group] != "" {
			return nil, ErrInvalid
		}
		groups[mapping.Group] = mapping.ProjectID
	}
	if len(exceptions) > 1000 {
		return nil, ErrInvalid
	}
	candidates := make(map[string]int)
	if len(exceptions) > 0 {
		for _, order := range source.Orders {
			id := orderHistoryID(source.Origin, order)
			if normalizeOrder(source.Origin, "", order).item.Mappable {
				candidates[id]++
			} else {
				// Mark the ID ambiguous even when the other row has admissible facts.
				candidates[id] += 2
			}
		}
	}
	overrides := map[string]string{}
	for _, exception := range exceptions {
		_, duplicated := overrides[exception.ID]
		if !lowerHex(exception.ID, 64) || duplicated || candidates[exception.ID] != 1 || exception.ProjectID != "" && !owned[exception.ProjectID] {
			return nil, ErrInvalid
		}
		overrides[exception.ID] = exception.ProjectID
	}
	return func(order Order) string {
		if order.Group == SQLiteUnassignedGroup || !asciiID(order.Group, 64) {
			return ""
		}
		if len(overrides) > 0 {
			if assigned, ok := overrides[orderHistoryID(source.Origin, order)]; ok {
				return assigned
			}
		}
		return groups[order.Group]
	}, nil
}

func orderHistoryID(origin string, order Order) string {
	return hashFields("bepusdt/history-id/v1", origin, order.TradeID)
}

func PreviewWithInvoiceMappings(source Snapshot, mappings []Mapping, exceptions []InvoiceMapping, target Target) (Report, error) {
	return preview(source, mappings, exceptions, target, true)
}

func preview(source Snapshot, mappings []Mapping, exceptions []InvoiceMapping, target Target, includeMappingFacts bool) (Report, error) {

	if source.Profile != SourceProfile || !lowerHex(source.Origin, 32) || source.Origin == strings.Repeat("0", 32) ||
		len(source.Orders) > maxRows || len(source.Wallets) > maxRows || len(source.RateSuggestions) > 100 ||
		len(mappings) > maxRows || len(target.Projects) > maxRows || len(target.History) > maxRows || len(target.Wallets) > maxRows || len(target.LiveReferences) > maxRows {
		return Report{}, ErrInvalid
	}
	p := make(map[string]bool)
	for _, id := range target.Projects {
		if !projectID(id) || p[id] {
			return Report{}, ErrInvalid
		}
		p[id] = true
	}
	resolve, err := InvoiceDestination(source, mappings, exceptions, target.Projects)
	if err != nil {
		return Report{}, err
	}
	m := map[string]string{}
	for _, mapping := range mappings {
		m[mapping.Group] = mapping.ProjectID
	}
	existing := make(map[string]PriorHistory)
	for _, r := range target.History {
		if !p[r.ProjectID] || !lowerHex(r.ID, 64) || !lowerHex(r.Fingerprint, 64) || existing[r.ID].ID != "" {
			return Report{}, ErrInvalid
		}
		existing[r.ID] = r
	}
	wallets := make(map[string]TargetWallet)
	for _, r := range target.Wallets {
		key, ok := publicKey(r.Network, r.Recipient)
		k := r.Network + ":" + key
		if !p[r.ProjectID] || !ok || wallets[k].ProjectID != "" && wallets[k].ProjectID != r.ProjectID {
			return Report{}, ErrInvalid
		}
		wallets[k] = r
	}
	liveRefs := make(map[string]bool)
	for _, r := range target.LiveReferences {
		if !p[r.ProjectID] || !asciiID(r.ExternalID, 128) {
			return Report{}, ErrInvalid
		}
		liveRefs[hashFields("bepusdt/merchant-ref/v1", r.ProjectID, r.ExternalID)] = true
	}
	rows, sums := orderedHistory(source, resolve, existing, liveRefs, includeMappingFacts)
	return Report{SourceAmountBasis: StoredSourceAmountBasis, Profile: SourceProfile, SourceOrderRows: len(source.Orders), SourceWalletRows: len(source.Wallets), History: rows, Totals: sums, Wallets: walletPreview(source, m, wallets),
		Settings: settingPreview(source)}, nil
}
