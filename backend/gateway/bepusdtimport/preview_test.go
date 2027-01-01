package bepusdtimport

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	a       = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	b       = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	origin  = "11111111111111111111111111111111"
	publicA = "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	publicB = "0xbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func fixtureOrder(trade, ext, group, fiat, money string, state int) Order {
	at := time.Date(2026, 11, 13, 10, 5, 0, 123000000, time.UTC)
	return Order{TradeID: trade, ExternalID: ext, Group: group, Method: "usdt.bep20", Fiat: fiat, Original: money, AssetAmount: "0.11",
		Status: state, Created: at, Expires: at.Add(20 * time.Minute)}
}

func TestPreviewHistoricalOnlyAndReplay(t *testing.T) {
	source := Snapshot{Profile: SourceProfile, Origin: origin, TimeoutSeconds: "1200", Orders: []Order{
		fixtureOrder("trade-a", "merch-private-ref", "shop-a", "USD", "1.20", 2),
		fixtureOrder("trade-a", "merch-private-ref", "shop-a", "USD", "1.2000", 2),
		fixtureOrder("trade-b", "still-private", "shop-a", "USD", "2.30", 5),
		fixtureOrder("trade-c", "jp-private", "shop-b", "JPY", "2459.00", 3),
	}, Wallets: []Wallet{{"shop-a", "usdt.bep20", publicA, true}, {"shop-a", "bsc.bnb", strings.ToUpper(publicA[:2]) + publicA[2:], true}}}
	// The source wire uses the lower-case 0x prefix; compare mixed public
	// account spelling without making it a checksum/ownership assertion.
	source.Wallets[1].Recipient = "0x" + strings.ToUpper(publicA[2:])
	target := Target{Projects: []string{a, b}}
	mappings := []Mapping{{"shop-a", a}, {"shop-b", b}}
	got, err := Preview(source, mappings, target)
	if err != nil || got.SourceOrderRows != 4 || got.SourceWalletRows != 2 || len(got.History) != 3 || len(got.Wallets) != 1 {
		t.Fatal("source batch did not produce bounded decisions")
	}
	var recorded HistoryItem
	for _, h := range got.History {
		switch h.Fiat {
		case "JPY":
			if h.Original != "2459" || h.Decision != ProposeHistory {
				t.Fatal("JPY history gained fractional units")
			}
		case "USD":
			if h.LegacyState == "recorded_paid" {
				recorded = h
				if h.Decision != ProposeHistory || h.Original != "1.20" {
					t.Fatal("legacy paid must be archival only")
				}
			} else if h.Decision != HandoffRequired || h.LegacyState != "confirming" {
				t.Fatal("old pending obligation lost")
			}
		default:
			t.Fatal("unexpected currency")
		}
	}
	if recorded.ID == "" || recorded.Fingerprint == "" || got.Wallets[0].Decision != PublicCandidate ||
		!reflect.DeepEqual(got.Totals, []CurrencyTotal{{a, "USD", 2, 1, "3.50", "1.20"}, {b, "JPY", 1, 0, "2459", "0"}}) {
		t.Fatal("archive projection combined currencies, inflated duplicates or changed callback/wallet policy")
	}
	wire, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, secretish := range []string{"trade-a", "merch-private-ref", "still-private", "jp-private", publicA, origin} {
		if strings.Contains(string(wire), secretish) {
			t.Fatal("preview reflected raw source identity")
		}
	}
	target.History = []PriorHistory{{recorded.ID, recorded.Fingerprint, a}}
	rerun, err := Preview(source, mappings, target)
	if err != nil || !reflect.DeepEqual(rerun.Totals, got.Totals) {
		t.Fatal("dedup changed represented legacy history")
	}
	for _, h := range rerun.History {
		if h.ID == recorded.ID && h.Decision != AlreadyRecorded {
			t.Fatal("replay planned another row")
		}
	}
	target.History[0].Fingerprint = strings.Repeat("f", 64)
	changed, err := Preview(source, mappings, target)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range changed.History {
		if h.ID == recorded.ID && (h.Decision != ReviewRequired || h.Reason != "prior_snapshot_conflict") {
			t.Fatal("changed source overwrote archive")
		}
	}
}

func TestPreviewScopePrecisionAndCandidateConflicts(t *testing.T) {
	unmapped := fixtureOrder("unmapped", "unmapped-ref", "unknown", "USD", "1.00", 2)
	oldTRC20 := fixtureOrder("dep", "deprecated-ref", "shop-a", "USD", "1.00", 2)
	oldTRC20.Method = "usdc.trc20"
	localTime := fixtureOrder("tz-local", "time-ref", "shop-a", "USD", "1.00", 2)
	localTime.Created = localTime.Created.In(time.FixedZone("ambiguous-server", 3600))
	s := Snapshot{Profile: SourceProfile, Origin: origin, Orders: []Order{
		fixtureOrder("same-trade", "ref-a", "shop-a", "USD", "1.10", 2),
		fixtureOrder("same-trade", "ref-b", "shop-b", "USD", "1.10", 2),
		fixtureOrder("same-ext-one", "reused", "shop-a", "USD", "2.10", 2),
		fixtureOrder("same-ext-two", "reused", "shop-a", "USD", "2.20", 3),
		fixtureOrder("same-ext-other", "reused", "shop-b", "USD", "3.10", 3),
		fixtureOrder("live-ref", "in-target", "shop-b", "USD", "3.10", 2),
		fixtureOrder("bad-jpy", "fractional", "shop-a", "JPY", "1.01", 2),
		unmapped, oldTRC20, localTime,
	}, Wallets: []Wallet{
		{"shop-a", "usdt.bep20", publicA, true},
		{"shop-b", "bsc.bnb", publicA, true},
		{"shop-b", "ethereum.eth", publicA, true},
		{"shop-a", "usdc.bep20", publicB, true},
		{"shop-a", "usdt.ton", "bad-address", true},
	}, RateSuggestions: []RateSuggestion{{"usdt.bep20", "USD", "~1.04"}, {"usdt.bep20", "CNY", "7.40"}}}
	m := []Mapping{{"shop-a", a}, {"shop-b", b}}
	target := Target{Projects: []string{a, b}, Wallets: []TargetWallet{{a, "eip155:56", publicA}}, LiveReferences: []TargetReference{{b, "in-target"}}}
	r, err := Preview(s, m, target)
	if err != nil {
		t.Fatal(err)
	}
	orders, wallets := map[string]int{}, map[string]int{}
	for _, x := range r.History {
		orders[x.Reason]++
	}
	for _, x := range r.Wallets {
		wallets[x.Reason]++
	}
	if !reflect.DeepEqual(orders, map[string]int{"same_trade_id_conflicting_rows": 1, "merchant_reference_reused": 2, "not_a_financial_effect": 1,
		"unmapped_shop": 1, "unsupported_legacy_method": 1, "invalid_source_fiat_amount": 1, "invalid_or_unzoned_time": 1, "live_target_reference_exists": 1}) {
		t.Fatal("order conflict or old-rail isolation changed")
	}
	if !reflect.DeepEqual(wallets, map[string]int{"public_address_conflicting_shop_maps": 2,
		"qualification_and_activation_required": 1, "target_has_other_public_address": 1, "invalid_public_address": 1}) {
		t.Fatal("network scope or existing public ownership changed")
	}
	if len(r.Settings) != 2 || r.Settings[0].Suggestion != "review_fixed_rate_manually" || r.Settings[1].Suggestion != "incompatible_legacy_rate" {
		t.Fatal("legacy exchange policy became active")
	}
	reversed := s
	reversed.Orders = append([]Order(nil), s.Orders...)
	for i, j := 0, len(reversed.Orders)-1; i < j; i, j = i+1, j-1 {
		reversed.Orders[i], reversed.Orders[j] = reversed.Orders[j], reversed.Orders[i]
	}
	other, err := Preview(reversed, m, target)
	if err != nil || !reflect.DeepEqual(other, r) {
		t.Fatal("preview changed with input ordering")
	}
	if _, err = Preview(s, []Mapping{{"shop-a", a}, {"shop-a", b}}, target); !errors.Is(err, ErrInvalid) {
		t.Fatal("ambiguous mappings were accepted")
	}
	if _, err = Preview(s, []Mapping{{"shop-a", "prj_cccccccccccccccccccccccccccccccc"}}, target); !errors.Is(err, ErrInvalid) {
		t.Fatal("unknown target was created implicitly")
	}
}

func TestInvoiceMappingReviewPreservesScopeAndConflicts(t *testing.T) {
	source := Snapshot{Profile: SourceProfile, Origin: origin, Orders: []Order{
		fixtureOrder("closed", "same-reference", "shop-a", "USD", "10.20", 2),
		fixtureOrder("active", "active-ref", "shop-a", "USD", "5.00", 5),
		fixtureOrder("unknown", "unknown-ref", SQLiteUnassignedGroup, "USD", "6.00", 3),
	}}
	target := Target{Projects: []string{a, b}, LiveReferences: []TargetReference{{ProjectID: b, ExternalID: "same-reference"}}}
	mappings := []Mapping{{"shop-a", a}}
	closed := orderHistoryID(source.Origin, source.Orders[0])
	review, err := PreviewWithInvoiceMappings(source, mappings, []InvoiceMapping{{closed, b}}, target)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range review.History {
		if row.ID == closed && (row.Decision != ReviewRequired || row.Reason != "live_target_reference_exists" || row.ProjectID != b || !row.Mappable) {
			t.Fatal("overridden target lost its conflict")
		}
	}
	for _, exception := range []InvoiceMapping{
		{orderHistoryID(source.Origin, source.Orders[1]), b},
		{orderHistoryID(source.Origin, source.Orders[2]), b},
		{closed, "prj_cccccccccccccccccccccccccccccccc"},
	} {
		if _, err = PreviewWithInvoiceMappings(source, mappings, []InvoiceMapping{exception}, target); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid override accepted")
		}
	}
	review, err = PreviewWithInvoiceMappings(source, mappings, []InvoiceMapping{{closed, ""}}, target)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range review.History {
		if row.ID == closed && (row.ProjectID != "" || row.Decision != ReviewRequired) {
			t.Fatal("excluded invoice was mapped")
		}
	}
	source.Orders = append(source.Orders, source.Orders[0])
	if _, err = PreviewWithInvoiceMappings(source, mappings, []InvoiceMapping{{closed, b}}, target); !errors.Is(err, ErrInvalid) {
		t.Fatal("duplicate source trade accepted a per-invoice override")
	}
}
