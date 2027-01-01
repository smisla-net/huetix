package gateway

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"github.com/smisla-net/huetix/backend/gateway/orderhttp"
)

type nativePreviewEpochFixtureDB struct {
	t       *testing.T
	invoice orderhttp.TRONInvoice
	epoch   string
}

func (f *nativePreviewEpochFixtureDB) Connect(context.Context) (driver.Conn, error) {
	return &nativePreviewEpochFixtureConn{fixture: f}, nil
}
func (*nativePreviewEpochFixtureDB) Driver() driver.Driver { return nil }

type nativePreviewEpochFixtureConn struct {
	driver.Conn
	fixture *nativePreviewEpochFixtureDB
}

func (*nativePreviewEpochFixtureConn) Close() error { return nil }
func (c *nativePreviewEpochFixtureConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	f := c.fixture
	if q != nativePreviewOrdersSQL || len(args) != 1 || args[0].Value != f.epoch {
		f.t.Error("unexpected preview read or watch epoch")
		return nil, errors.New("unexpected query")
	}
	a := f.invoice
	return leaseValues(a.ProjectID, a.TradeID, a.Method, a.RecipientHex, a.Raw, a.CreatedAt, a.ExpiresAt, int64(100)), nil
}

type nativePreviewEpochFixtureSource struct {
	ethNativeSource
	head, final ethsource.Header
	headers     map[int64]ethsource.Header
	onBlock     func()
	address     string
	raw         string
	blockReads  int
}

func (s *nativePreviewEpochFixtureSource) BuyerHeads(context.Context) (ethsource.Heads, error) {
	return ethsource.Heads{Latest: s.head, Finalized: s.final}, nil
}
func (s *nativePreviewEpochFixtureSource) Header(_ context.Context, n int64) (ethsource.Header, error) {
	if h, ok := s.headers[n]; ok {
		return h, nil
	}
	return ethsource.Header{}, errors.New("unexpected numbered block")
}
func (s *nativePreviewEpochFixtureSource) BuyerBlock(_ context.Context, h ethsource.Header, scope []string) ([]ethnative.BuyerTransfer, error) {
	if len(scope) != 1 || scope[0] != s.address || s.headers[h.Height] != h {
		return nil, errors.New("unexpected preview block or scope")
	}
	s.blockReads++
	if s.onBlock != nil {
		f := s.onBlock
		s.onBlock = nil
		f()
	}
	return []ethnative.BuyerTransfer{{Recipient: s.address, Raw: s.raw}}, nil
}

func TestEthereumNativeBuyerPreviewDoesNotReuseRevokedGeneration(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	a := orderhttp.TRONInvoice{TradeID: strings.Repeat("a", 18), ProjectID: "fixture-a", Raw: "64000000000000",
		Method: ethrail.Native, RecipientHex: "0x" + strings.Repeat("a", 40), CreatedAt: now.Add(-10 * time.Second), ExpiresAt: now.Add(time.Minute)}
	b := orderhttp.TRONInvoice{TradeID: strings.Repeat("b", 18), ProjectID: "fixture-b", Raw: "100000",
		Method: ethrail.USDC, RecipientHex: "0x" + strings.Repeat("b", 40), CreatedAt: a.CreatedAt, ExpiresAt: a.ExpiresAt}
	block := func(h int64, id string, ago time.Duration) ethsource.Header {
		return ethsource.Header{Height: h, Hash: "0x" + strings.Repeat(id, 64), Time: now.Add(-ago).Unix()}
	}
	source := &nativePreviewEpochFixtureSource{address: a.RecipientHex, raw: a.Raw,
		head: block(103, "3", 2*time.Second), final: block(100, "0", time.Minute),
		headers: map[int64]ethsource.Header{102: block(102, "2", 3*time.Second), 103: block(103, "3", 2*time.Second), 104: block(104, "4", time.Second)}}
	f := &nativePreviewEpochFixtureDB{t: t, invoice: a}
	db := sql.OpenDB(f)
	t.Cleanup(func() { _ = db.Close() })
	rt := &ethRuntime{db: db, epoch: "native-preview-fixture", nativeSource: source,
		cfg: EthereumRuntimeConfig{Native: true, NativeBuyerPreview: true}}
	rt.setVerified(ethrail.Native, true)
	rt.setVerified(ethrail.USDC, true)
	f.epoch = rt.tokenEpoch(ethrail.Native)
	original := f.epoch
	bKey := ethPreviewKey{b.ProjectID, b.TradeID, b.Method, b.RecipientHex, b.Raw, b.CreatedAt.UnixMilli(), b.ExpiresAt.UnixMilli()}
	rt.buyerPreview.last.Store(&ethTokenPreviewSnapshot{ethPreviewSnapshot{now, map[ethPreviewKey]bool{bKey: true}},
		map[string]string{ethrail.USDC: rt.tokenEpoch(ethrail.USDC)}})
	d := rt.dispatch("https://pay.example.org")
	var st nativeBuyerPass
	run := func() {
		t.Helper()
		if e := rt.nativePreviewOnce(t.Context(), &st); e != nil {
			t.Fatal(e)
		}
	}
	run()
	if !d.BuyerConfirming(a) || !d.BuyerConfirming(b) || source.blockReads != 1 {
		t.Fatal("qualified baseline must show both exact hints")
	}
	source.onBlock = func() {
		rt.setVerified(ethrail.Native, false)
		if d.BuyerConfirming(a) || !d.BuyerConfirming(b) {
			t.Error("revoked native advisory stayed visible during in-flight fetch")
		}
		rt.setVerified(ethrail.Native, true)
	}
	run()
	if d.BuyerConfirming(a) || !d.BuyerConfirming(b) || source.blockReads != 2 {
		t.Error("an older generation's late native publication revived the hint")
	}
	f.epoch = rt.tokenEpoch(ethrail.Native)
	if f.epoch == "" || f.epoch == original {
		t.Fatal("expected a different qualified native epoch after the incident")
	}
	run() // No new block yet; old in-memory hits must not be re-tagged.
	if d.BuyerConfirming(a) || !d.BuyerConfirming(b) || source.blockReads != 2 {
		t.Error("requalification reused the native hit without new block evidence")
	}
	source.head = source.headers[104]
	run()
	if !d.BuyerConfirming(a) || !d.BuyerConfirming(b) || source.blockReads != 3 {
		t.Fatal("fresh native observation must restore just the normal hint")
	}
}
