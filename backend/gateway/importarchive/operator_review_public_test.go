package importarchive

import (
	"encoding/json"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/smisla-net/huetix/backend/gateway/bepusdtimport"
)

func TestOperatorReviewInvoiceMappings(t *testing.T) {
	const origin = "11111111111111111111111111111111"
	const shopA = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const shopB = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const privateTrade = "synthetic-private-trade"
	const privateReference = "synthetic-private-shop-reference"
	const privateWallet = "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const privatePath = "/synthetic/private-backups/merchant-name.sqlite"
	const group = "reviewed-source-group"

	input := `{
		"format":"` + bepusdtimport.ArchiveFormat + `",
		"source_profile":"` + bepusdtimport.SourceProfile + `",
		"origin":"` + origin + `",
		"time_basis":"` + bepusdtimport.ArchiveTimeBasis + `",
		"orders":[{
			"group":"` + group + `","trade_id":"` + privateTrade + `","external_id":"` + privateReference + `",
			"method":"usdt.bep20","fiat":"USD","original":"7.12","asset_amount":"0.11","status":2,
			"created_utc":"2026-11-13T10:05:00.123Z","expires_utc":"2026-11-13T10:25:00.123Z"
		}],
		"wallets":[{"group":"` + group + `","method":"usdt.bep20","recipient":"` + privateWallet + `","enabled":true}],
		"settings":{"payment_timeout_seconds":"1200","rate_hints":[{"method":"usdt.bep20","fiat":"USD","syntax":"200"}]}
	}`
	r, err := OpenOperatorReview(strings.NewReader(input), origin)
	if err != nil {
		t.Fatal(err)
	}
	mappings := []bepusdtimport.Mapping{{Group: group, ProjectID: shopA}}
	target := bepusdtimport.Target{Projects: []string{shopA, shopB}}
	base, err := r.ViewInvoiceMappings(mappings, nil, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(base.History.History) != 1 || base.History.History[0].ProjectID != shopA {
		t.Fatal("group mapping did not assign the archived invoice")
	}
	changes := []bepusdtimport.InvoiceMapping{{ID: base.History.History[0].ID, ProjectID: shopB}}
	view, err := r.ViewInvoiceMappings(mappings, changes, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.History.History) != 1 || len(view.Groups) != 1 ||
		view.Groups[0] != (ReviewGroup{Group: group, ProjectID: shopA, Rows: 1, Mappable: true}) ||
		view.History.History[0].ProjectID != shopB || view.History.History[0].Decision != bepusdtimport.ProposeHistory ||
		view.History.History[0].Original != "7.12" || view.History.History[0].AssetAmount != "0.110000000000000000" ||
		view.History.SourceAmountBasis != bepusdtimport.StoredSourceAmountBasis ||
		len(view.History.Wallets) != 0 || len(view.History.Settings) != 0 ||
		view.ProjectionSHA256 == "" || view.ProjectionSHA256 != base.ProjectionSHA256 ||
		view.ReviewSHA256 == "" || view.ReviewSHA256 == base.ReviewSHA256 {
		t.Fatal("owner review did not preserve exact archived facts and bind the invoice assignment")
	}
	public, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{privateTrade, privateReference, privateWallet, origin, privatePath} {
		if strings.Contains(string(public), private) {
			t.Fatal("owner review exposed a private source field")
		}
	}
	if _, err := r.ViewInvoiceMappings(mappings, changes, bepusdtimport.Target{Projects: []string{shopA}}); !errors.Is(err, ErrPlan) {
		t.Fatal("invoice override admitted its own target authority")
	}
	if foreign, err := OpenOperatorReview(strings.NewReader(input), "22222222222222222222222222222222"); foreign != nil || !errors.Is(err, ErrScope) {
		t.Fatal("archive admitted a different source installation")
	}
	unknown := strings.Replace(input, `"time_basis":`, `"source_path":"`+privatePath+`","time_basis":`, 1)
	if invalid, err := OpenOperatorReview(strings.NewReader(unknown), origin); invalid != nil || !errors.Is(err, ErrPlan) || strings.Contains(err.Error(), privatePath) {
		t.Fatal("private source metadata escaped malformed input redaction")
	}
	failed := iotest.ErrReader(&fs.PathError{Op: "read", Path: privatePath, Err: fs.ErrPermission})
	if invalid, err := OpenOperatorReview(failed, origin); invalid != nil || !errors.Is(err, ErrPlan) || strings.Contains(err.Error(), privatePath) {
		t.Fatal("private reader path escaped error redaction")
	}
}
