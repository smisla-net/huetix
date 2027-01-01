package bepusdtimport

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

const exampleArchive = `{
 "format":"huetix-bepusdt-history-json-v1",
 "source_profile":"bepusdt-main-8a91be6a-projection-v1",
 "origin":"11111111111111111111111111111111",
 "time_basis":"UTC",
 "orders":[{
  "group":"shop-a", "trade_id":"sample:old:order", "external_id":"sample:archive-ref",
  "method":"usdt.bep20", "fiat":"JPY", "original":"2459.00", "asset_amount":"0.11",
  "status":2, "created_utc":"2026-11-13T10:05:00.123Z", "expires_utc":"2026-11-13T10:25:00.123Z"
 }],
 "wallets":[{
  "group":"shop-a", "method":"usdt.bep20", "recipient":"0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "enabled":true
 }],
 "settings":{"payment_timeout_seconds":"1200","rate_hints":[{"method":"usdt.bep20","fiat":"JPY","syntax":"200"}]}
}`

func TestArchiveStrictOfflineScopeAndReplay(t *testing.T) {
	target := Target{Projects: []string{a, b}}
	mapping := []Mapping{{"shop-a", a}}
	got, err := PreviewArchive(strings.NewReader(exampleArchive), mapping, target)
	if err != nil || !lowerHex(got.ArchiveSHA256, 64) || len(got.Report.History) != 1 || len(got.Report.Wallets) != 1 || len(got.Report.Totals) != 1 || len(got.Report.Settings) != 2 {
		t.Fatal("valid offline projection did not reach scoped preview")
	}
	h := got.Report.History[0]
	if h.ProjectID != a || h.Decision != ProposeHistory || h.LegacyState != "recorded_paid" ||
		h.Fiat != "JPY" || h.Original != "2459" || got.Report.Wallets[0].Decision != PublicCandidate ||
		got.Report.Totals[0].LegacyReportedPaidSourceFiatTotal != "2459" {
		t.Fatal("history-only order changed value, project, or semantics")
	}
	j, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(j, []byte("sample:archive-ref")) || bytes.Contains(j, []byte("sample:old:order")) ||
		bytes.Contains(j, []byte(publicA)) {
		t.Fatal("raw source record reflected")
	}
	target.History = []PriorHistory{{h.ID, h.Fingerprint, a}}
	replay, err := PreviewArchive(strings.NewReader(exampleArchive+"\n"), mapping, target)
	if err != nil || replay.ArchiveSHA256 == got.ArchiveSHA256 || replay.Report.History[0].Decision != AlreadyRecorded ||
		!reflect.DeepEqual(replay.Report.Totals, got.Report.Totals) {
		t.Fatal("archive byte identity and semantic rerun identity conflated")
	}
	other, err := PreviewArchive(strings.NewReader(exampleArchive), []Mapping{{"shop-a", b}}, target)
	if err != nil || other.Report.History[0].Decision != ReviewRequired || other.Report.History[0].Reason != "prior_snapshot_conflict" {
		t.Fatal("existing origin silently moved to a different project")
	}
	unmapped, err := PreviewArchive(strings.NewReader(exampleArchive), nil, target)
	if err != nil || unmapped.Report.History[0].Decision != ReviewRequired || unmapped.Report.History[0].Reason != "unmapped_shop" {
		t.Fatal("archive chose its own project without operator mapping")
	}
}

func TestArchiveRejectsHiddenFieldsAndAmbiguousSyntax(t *testing.T) {
	change := func(old, new string) string {
		t.Helper()
		if !strings.Contains(exampleArchive, old) {
			t.Fatal("fixture anchor lost")
		}
		return strings.Replace(exampleArchive, old, new, 1)
	}
	for _, tc := range []struct{ name, data string }{
		{"wrong-format", change(ArchiveFormat, "old-database-dump")},
		{"unknown-profile", change(SourceProfile, "untested-upstream-format")},
		{"case-alias", change(`"origin":`, `"Origin":`)},
		{"duplicate", change(`"format":`, `"format":"huetix-bepusdt-history-json-v1","format":`)},
		{"nested-duplicate", change(`"status":2`, `"status":2,"status":2`)},
		{"escaped", change(`"fiat"`, `"f\u0069at"`)},
		{"target-chosen-by-file", change(`"time_basis":`, `"project_id":"prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","time_basis":`)},
		{"callback-data", change(`"status":2`, `"status":2,"notify_url":"synthetic-sensitive-not-to-reflect"`)},
		{"private-data", change(`"enabled":true`, `"enabled":true,"seed":"synthetic-sensitive-not-to-reflect"`)},
		{"global-rpc-secrets", change(`"rate_hints":`, `"rpc_token":"synthetic-sensitive-not-to-reflect","rate_hints":`)},
		{"numeric-money", change(`"2459.00"`, "2459.00")},
		{"status-coercion", change(`"status":2`, `"status":2e0`)},
		{"nullable-wallets", change(`"wallets":[{`, `"wallets":null,"unexpected":[{`)},
		{"wrong-time-basis", change(`"UTC"`, `"LOCAL"`)},
		{"legacy-no-offset", change(`2026-11-13T10:05:00.123Z`, `2026-11-13 10:05:00`)},
		{"offset-alias", change(`2026-11-13T10:05:00.123Z`, `2026-11-13T10:05:00.123+00:00`)},
		{"beyond-nanoseconds", change(`2026-11-13T10:05:00.123Z`, `2026-11-13T10:05:00.1230000001Z`)},
		{"extra-root", exampleArchive + " {}"},
		{"invalid-utf8", exampleArchive + "\xff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := PreviewArchive(strings.NewReader(tc.data), []Mapping{{"shop-a", a}}, Target{Projects: []string{a}})
			if !errors.Is(err, ErrInvalidArchive) || out.ArchiveSHA256 != "" || len(out.Report.History) != 0 ||
				strings.Contains(err.Error(), "synthetic-sensitive-not-to-reflect") {
				t.Fatal("malformed or private archive returned a partial preview")
			}
		})
	}
}

type archiveOverread struct{ n int }

func (r *archiveOverread) Read(p []byte) (int, error) {
	r.n += len(p)
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

type archiveReadFailure struct{}

func (archiveReadFailure) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestArchiveByteAndRowCapsAreEnforced(t *testing.T) {
	r := &archiveOverread{}
	if result, err := PreviewArchive(r, nil, Target{}); !errors.Is(err, ErrInvalidArchive) || r.n != MaxArchiveBytes+1 || result.ArchiveSHA256 != "" {
		t.Fatal("archive reader crossed its maximum")
	}
	if _, err := PreviewArchive(archiveReadFailure{}, nil, Target{}); !errors.Is(err, ErrInvalidArchive) {
		t.Fatal("external reader failure leaked its cause or produced a partial result")
	}
	const row = `{"group":"shop-a","method":"usdt.bep20","recipient":"0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","enabled":true}`
	legacy := strings.Replace(exampleArchive, `"wallets":[{`, `"wallets":[`+strings.Repeat(row+",", maxRows)+"{", 1)
	if len(legacy) > MaxArchiveBytes {
		t.Fatal("row cap test masked by byte cap")
	}
	if _, err := PreviewArchive(strings.NewReader(legacy), nil, Target{}); !errors.Is(err, ErrInvalidArchive) {
		t.Fatal("oversized row roster was admitted")
	}
}
