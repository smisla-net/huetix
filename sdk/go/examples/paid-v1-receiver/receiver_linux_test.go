//go:build linux && huetix_sdk_paid_v1_receiver_example

package paidv1receiver

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smisla-net/huetix/sdk/go"
	savedintent "github.com/smisla-net/huetix/sdk/go/examples/saved-intent"
)

const (
	exampleHost     = "receiver.example.test"
	examplePath     = "/paid/huetix-v1"
	exampleA        = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	exampleB        = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	exampleKey      = "synthetic-stock-v1-A-fixture-only"
	exampleTrade    = "A1b2C3d4E5f6G7h8J9"
	exampleRef      = "demo=42&batch=1"
	exampleBearer   = "hxp1_AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE"
	exampleCallback = `{"actual_amount":"12.31","amount":12.3,"block_transaction_id":"0xabababababababababababababababababababababababababababababababab","order_id":"demo=42\u0026batch=1","signature":"8ace86a74e2ef5548bd267947d2da2fb","status":2,"token":"0x1111111111111111111111111111111111111111","trade_id":"A1b2C3d4E5f6G7h8J9"}`
	exampleWireSHA  = "5d01b56461f2dfae89905f84c7c097fac7eb749490282fad3b66628c08b3825e"
)

// This one-order file is only a synthetic transaction+readback witness. It
// does not model a multi-process merchant DB. Use the SDK's separate SQLite
// acceptance case for real concurrent transaction fencing.
type demoStore struct {
	binding          savedintent.Binding // independently retained issuance, never from the mock GET
	record           string
	dropCommitResult bool
	beforeParentSync func() error // test-only fault; a nil result never replaces fsync
}

func (s *demoStore) LoadIssued(ctx context.Context, project, trade string) (savedintent.Binding, error) {
	if ctx.Err() != nil || project != s.binding.ProjectID || trade != s.binding.TradeID {
		return savedintent.Binding{}, errUnconfirmed
	}
	return s.binding, nil
}

func (s *demoStore) FrozenV1Key(ctx context.Context, project string, version int32) ([]byte, error) {
	if ctx.Err() != nil || project != s.binding.ProjectID || version != s.binding.SigningKeyVersion {
		return nil, errUnconfirmed
	}
	return []byte(exampleKey), nil
}

func (s *demoStore) readback() (merchant.PaidV1CommitReceipt, error) {
	var r merchant.PaidV1CommitReceipt
	data, err := os.ReadFile(s.record)
	if err != nil {
		return r, err
	}
	if json.Unmarshal(data, &r) != nil || r.Kind != merchant.PaidV1CommitNew || r.EffectCount != 1 {
		return merchant.PaidV1CommitReceipt{}, errUnconfirmed
	}
	return r, nil
}

func (s *demoStore) syncParent(parent *os.File) error {
	if s.beforeParentSync != nil {
		if err := s.beforeParentSync(); err != nil {
			return err
		}
	}
	return parent.Sync()
}

func (s *demoStore) durableReadback() (merchant.PaidV1CommitReceipt, error) {
	parent, err := os.Open(filepath.Dir(s.record))
	if err != nil {
		return merchant.PaidV1CommitReceipt{}, errUnconfirmed
	}
	defer parent.Close()
	// Visibility of an os.Link in page cache does not prove crash durability.
	// Every ACK path, including a retry on a fresh store, must sync the parent
	// then independently read the exact record back.
	if err := s.syncParent(parent); err != nil {
		return merchant.PaidV1CommitReceipt{}, errUnconfirmed
	}
	return s.readback()
}

func (s *demoStore) CommitPaid(ctx context.Context, c merchant.PaidV1Credit) (merchant.PaidV1CommitReceipt, error) {
	b := s.binding
	if ctx.Err() != nil || c.Event.ProjectID != b.ProjectID || c.Event.TradeID != b.TradeID ||
		c.Event.ExternalOrderID != b.ExternalOrderID || c.KeyVersion != int64(b.SigningKeyVersion) ||
		c.Recipient != b.Recipient || c.USD != b.IssuedUSD || c.USDT != b.PayableUSDT {
		return merchant.PaidV1CommitReceipt{}, errUnconfirmed
	}
	r, err := s.readback()
	if err == nil {
		if r.Credit != c {
			return merchant.PaidV1CommitReceipt{}, errUnconfirmed
		}
		confirmed, err := s.durableReadback()
		if err != nil || confirmed != r {
			return merchant.PaidV1CommitReceipt{}, errUnconfirmed
		}
		confirmed.Kind = merchant.PaidV1CommitExactReplay
		return confirmed, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return merchant.PaidV1CommitReceipt{}, errUnconfirmed
	}
	r = merchant.PaidV1CommitReceipt{Credit: c, Kind: merchant.PaidV1CommitNew, EffectCount: 1}
	data, err := json.Marshal(r)
	if err != nil {
		return merchant.PaidV1CommitReceipt{}, errUnconfirmed
	}
	dir := filepath.Dir(s.record)
	f, err := os.CreateTemp(dir, ".credit-")
	if err != nil {
		return merchant.PaidV1CommitReceipt{}, errUnconfirmed
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	syncErr, closeErr := f.Sync(), f.Close()
	if err != nil || syncErr != nil || closeErr != nil || os.Link(f.Name(), s.record) != nil {
		return merchant.PaidV1CommitReceipt{}, errUnconfirmed
	}
	got, err := s.durableReadback()
	if err != nil || got != r || s.dropCommitResult {
		return merchant.PaidV1CommitReceipt{}, errUnconfirmed
	}
	return got, nil
}

func TestMerchantPaidV1ReceiverExample(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal("synthetic TLS key unavailable")
	}
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{exampleHost},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, NotBefore: now.Add(-time.Minute),
		NotAfter: now.Add(10 * time.Minute), IsCA: true, BasicConstraintsValid: true,
		KeyUsage:    x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal("synthetic TLS certificate unavailable")
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal("synthetic TLS trust unavailable")
	}
	d := t.TempDir()
	trust := filepath.Join(d, "only-test-ca.pem")
	if err := os.WriteFile(trust, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal("synthetic TLS trust file unavailable")
	}
	t.Setenv("SSL_CERT_FILE", trust)
	t.Setenv("SSL_CERT_DIR", t.TempDir())
	roots := x509.NewCertPool()
	roots.AddCert(cert)

	var origin atomic.Value
	var route atomic.Pointer[Receiver]
	var reads atomic.Uint32
	var swapTrade atomic.Bool
	api := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == examplePath {
			if receiver := route.Load(); receiver != nil {
				receiver.ServeHTTP(w, req)
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
			return
		}
		if req.TLS == nil || !req.TLS.HandshakeComplete || req.Method != http.MethodGet ||
			req.Header.Get("Authorization") != "Bearer "+exampleBearer {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		switch req.URL.Path {
		case "/api/merchant/v1/connection":
			if req.Header.Get("X-Huetix-Expected-Project") != exampleA || req.URL.RawQuery != "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = io.WriteString(w, "{\"same_project\":true}")
		case "/api/merchant/v1/order":
			ref := req.URL.Query().Get("external_order_id")
			if ref != exampleRef || req.Header.Get("X-Huetix-Expected-Project") != "" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			reads.Add(1)
			trade := exampleTrade
			if swapTrade.Load() {
				trade = "B1b2C3d4E5f6G7h8J9"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{
				"external_order_id": ref, "trade_id": trade, "trade_type": savedintent.Method,
				"fiat": "USD", "mode": "fixed", "money": "12.30", "amount": "12.3100",
				"amount_raw": "12310000000000000000", "rate": "1.001", "rate_unit": "USD/USDT",
				"crypto": "USDT", "address": "0x" + strings.Repeat("1", 40), "status": 2, "expired_at": 1,
				"chain_id": 56, "decimals": 18, "token_contract": savedintent.Token,
				"payment_url": origin.Load().(string) + "/pay/checkout/" + trade,
			}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	srv := httptest.NewUnstartedServer(api)
	if tcp, ok := srv.Listener.Addr().(*net.TCPAddr); !ok || tcp.IP.String() != "127.0.0.1" {
		srv.Listener.Close()
		t.Fatal("fixture requires isolated IPv4 loopback")
	}
	srv.Config.ReadTimeout, srv.Config.WriteTimeout = 3*time.Second, 3*time.Second
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{
		Certificate: [][]byte{der}, PrivateKey: key,
	}}}
	srv.StartTLS()
	defer srv.Close()
	origin.Store(srv.URL)
	target := srv.Listener.Addr().String()
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
		DisableKeepAlives: true, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if network != "tcp" || address != exampleHost+":443" {
				return nil, errUnconfirmed
			}
			return (&net.Dialer{}).DialContext(ctx, "tcp4", target)
		}}
	defer transport.CloseIdleConnections()
	callbackClient := &http.Client{Transport: transport, Timeout: 4 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	saved := savedintent.Binding{Intent: savedintent.Intent{CheckoutOrigin: srv.URL, ProjectID: exampleA,
		ExternalOrderID: exampleRef, USDPrice: "12.30", SigningKeyVersion: 1},
		TradeID: exampleTrade, Recipient: "0x" + strings.Repeat("1", 40), IssuedUSD: "12.30",
		PayableUSDT: "12.3100", PayableAtomic: "12310000000000000000", RateUSDPerUSDT: "1.001", ExpiresAt: 1}
	file := filepath.Join(d, "merchant-effect.json")
	start := func(project, record string, drop bool, beforeSync func() error) (*Receiver, *demoStore) {
		t.Helper()
		store := &demoStore{binding: saved, record: record, dropCommitResult: drop, beforeParentSync: beforeSync}
		r, err := New(project, exampleHost, examplePath, store)
		if err != nil {
			t.Fatal("example receiver configuration refused")
		}
		route.Store(r)
		return r, store
	}
	ack := func(body string, status int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+exampleHost+examplePath, strings.NewReader(body))
		if err != nil {
			t.Fatal("synthetic callback request unavailable")
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := callbackClient.Do(req)
		if err != nil {
			t.Fatal("direct TLS callback unavailable")
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, 1))
		if err != nil || len(data) != 0 || resp.StatusCode != status || resp.Header.Get("Cache-Control") != "no-store" ||
			resp.TLS == nil || resp.TLS.ServerName != exampleHost || len(resp.TLS.VerifiedChains) == 0 {
			t.Fatal("direct HTTPS ACK boundary not as expected")
		}
	}
	r, store := start(exampleA, file, true, nil)
	swapTrade.Store(true)
	if paid, err := r.ReadPaid(ctx, exampleBearer, exampleTrade); paid || err == nil {
		t.Fatal("same-project wrong invoice was reported paid")
	}
	swapTrade.Store(false)
	if paid, err := r.ReadPaid(ctx, exampleBearer, exampleTrade); !paid || err != nil || reads.Load() != 2 {
		t.Fatal("ordinary project confirmation and paid GET did not match the stored order")
	}
	if _, err := store.readback(); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("paid GET created a merchant effect")
	}
	start(exampleB, file, false, nil)
	ack(exampleCallback, 404)
	if _, err := store.readback(); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("foreign callback created a merchant effect")
	}
	route.Store(r)
	ack(exampleCallback, 503)
	first, err := store.readback()
	if err != nil || first.EffectCount != 1 || first.Credit.Event.ProjectID != exampleA ||
		first.Credit.Event.TradeID != exampleTrade || first.Credit.Event.WireSHA256 != exampleWireSHA {
		t.Fatal("missing exact single merchant effect after masked COMMIT")
	}
	_, fresh := start(exampleA, file, false, nil)
	ack(exampleCallback, 200)
	ack(" "+exampleCallback, 503)
	last, err := fresh.readback()
	if err != nil || first != last || reads.Load() != 2 {
		t.Fatal("replay changed the saved merchant effect or depended on a new paid GET")
	}
	// Independent fault journal for the same synthetic A invoice. B was a
	// negative isolation check above, not a second positive merchant credit.
	faultFile := filepath.Join(d, "merchant-parent-sync-fault.json")
	var failures atomic.Uint32
	denySync := func() error {
		failures.Add(1)
		return errors.New("synthetic parent sync unavailable")
	}
	_, preSync := start(exampleA, faultFile, false, denySync)
	ack(exampleCallback, 503)
	pending, err := preSync.readback() // visibility only, never proof of durability or ACK
	if err != nil || pending != first || failures.Load() != 1 {
		t.Fatal("first parent-sync fault did not follow the exact linked record")
	}
	_, retry := start(exampleA, faultFile, false, denySync)
	ack(exampleCallback, 503)
	stillPending, err := retry.readback()
	if err != nil || stillPending != pending || failures.Load() != 2 {
		t.Fatal("replay ACKed or did not reattempt the failed durability check")
	}
	_, recovered := start(exampleA, faultFile, false, nil)
	ack(exampleCallback, 200)
	certain, err := recovered.readback()
	if err != nil || certain != pending || certain.EffectCount != 1 || reads.Load() != 2 {
		t.Fatal("recovered replay did not ACK the same one synced effect")
	}
	t.Log("PASS GO_SDK_V1_EXAMPLE_PARENT_SYNC_NEW_AND_REPLAY_503_RECOVER_ONE_A_ACK")
	t.Log("PASS GO_SDK_V1_EXAMPLE_PAID_GET_DIRECT_TLS_UNKNOWN_COMMIT_ONE_EFFECT_ACK_EXACT_REPLAY")
}
