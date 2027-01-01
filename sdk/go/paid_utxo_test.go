package merchant

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

const utxoProject = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const utxoOtherProject = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// Captured from sendUTXOMerchant and delivery.FreezeUTXO at 485259d8 with
// synthetic public programs, two outputs of one BTC tx and one LTC output.
// Keep the actual request bytes, including the escaped '&' in the order ID.
type utxoVector struct {
	Order    json.RawMessage
	Body     json.RawMessage
	Conflict json.RawMessage
	binding  PaidUTXOBinding
}

type utxoTransport func(*http.Request) (*http.Response, error)

func (f utxoTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func utxoVectors(t *testing.T) []utxoVector {
	t.Helper()
	raw, err := os.ReadFile("testdata/paid_utxo.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []utxoVector
	if json.Unmarshal(raw, &vectors) != nil || len(vectors) != 3 {
		t.Fatal("wrong stock vectors")
	}
	for i := range vectors {
		v := &vectors[i]
		in := CreateOrderInput{ExternalOrderID: []string{"order&day=1/a", "order&day=1/b", "order&day=1/c"}[i], Money: []string{"0.50", "0.83", "12.00"}[i], TradeType: "bitcoin.btc"}
		contract := "bitcoin-v1"
		if i == 2 {
			in.TradeType = "litecoin.ltc"
			contract = "litecoin-v1"
		}
		in.PaymentContract = &contract
		client, err := NewClient("https://checkout.example.test", fixtureBearer(1))
		if err != nil {
			t.Fatal(err)
		}
		client.http.Transport = utxoTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != orderPath || r.Method != http.MethodPost {
				t.Fatal("unexpected API call")
			}
			var got map[string]string
			if json.NewDecoder(r.Body).Decode(&got) != nil || got["payment_contract"] != contract ||
				got["external_order_id"] != in.ExternalOrderID || got["trade_type"] != in.TradeType ||
				got["money"] != in.Money || got["fiat"] != "USD" {
				t.Fatal("order intent mismatch")
			}
			return &http.Response{StatusCode: 201, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(v.Order)), ContentLength: int64(len(v.Order))}, nil
		})
		o, err := client.CreateOrder(context.Background(), in)
		if err != nil || o.Created == nil || !*o.Created || o.Status != Waiting {
			t.Fatalf("stock order %d: %v", i, err)
		}
		v.binding = PaidUTXOBinding{ProjectID: utxoProject, KeyVersion: 7, SigningKey: []byte("fake-merchant-test-key-7"), Saved: o}
	}
	return vectors
}

func utxoPost(body []byte) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/paid", bytes.NewReader(body))
	r.Host = "merchant.example.test"
	r.TLS = &tls.ConnectionState{HandshakeComplete: true, ServerName: r.Host}
	r.Header.Set("Content-Type", "application/json")
	return r
}

func TestPaidUTXOStockCalls(t *testing.T) {
	for i, v := range utxoVectors(t) {
		d, err := ReadPaidUTXO(utxoPost(v.Body))
		if err != nil || d.TradeIDHint() != v.binding.Saved.TradeID {
			t.Fatalf("parse %d: %v", i, err)
		}
		c, err := d.Verify(v.binding)
		sha := sha256.Sum256(v.Body)
		if err != nil || c.ProjectID != utxoProject || c.ExternalOrderID != v.binding.Saved.ExternalOrderID ||
			c.TradeID != v.binding.Saved.TradeID || c.KeyVersion != 7 || c.WireSHA256 != hex.EncodeToString(sha[:]) ||
			c.Vout != []uint32{0, 1, 17}[i] || c.AmountRaw != []string{"500", "830", "12000000"}[i] ||
			c.TxHash != strings.Repeat("a1", 32) || c.EventID != fmt.Sprintf("%s:%s:%d", *v.binding.Saved.Network, c.TxHash, c.Vout) {
			t.Fatalf("verification %d: %v", i, err)
		}
		if _, err := ReadPaidV1(utxoPost(v.Body)); err == nil {
			t.Fatal("legacy verifier accepted UTXO")
		}
		encoded, err := json.Marshal(v.binding)
		if err != nil || bytes.Contains(encoded, []byte("SigningKey")) || strings.Contains(fmt.Sprintf("%#v %v", v.binding, d), "fake-merchant") {
			t.Fatal("formatted binding leaked key")
		}
	}
}

// The stock sender can sign the same output for another (synthetic) trade.
// Its signature and terms are valid. Only the merchant store can detect the
// conflicting event across different saved trade IDs.
func TestPaidUTXOSameEventDifferentTrade(t *testing.T) {
	v := utxoVectors(t)
	var ids []string
	for _, pair := range []struct {
		body []byte
		b    PaidUTXOBinding
	}{{v[0].Body, v[0].binding}, {v[1].Conflict, v[1].binding}} {
		d, err := ReadPaidUTXO(utxoPost(pair.body))
		if err != nil {
			t.Fatal(err)
		}
		credit, err := d.Verify(pair.b)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, credit.EventID)
	}
	if ids[0] != ids[1] || v[0].binding.Saved.TradeID == v[1].binding.Saved.TradeID {
		t.Fatal("expected one outpoint for two trades")
	}
}

func TestPaidUTXORefusesMismatches(t *testing.T) {
	v := utxoVectors(t)[0]
	d, err := ReadPaidUTXO(utxoPost(v.Body))
	if err != nil {
		t.Fatal(err)
	}
	wrongNetwork, wrongContract, wrongRaw := "litecoin:main", "litecoin-v1", "501"
	digits := int64(9)
	for name, change := range map[string]func(*PaidUTXOBinding){
		"project":  func(b *PaidUTXOBinding) { b.ProjectID = utxoOtherProject },
		"key":      func(b *PaidUTXOBinding) { b.SigningKey = []byte("different-synthetic-key") },
		"version":  func(b *PaidUTXOBinding) { b.KeyVersion = 0 },
		"trade":    func(b *PaidUTXOBinding) { b.Saved.TradeID = "BcDeFgHiJkLmNoPqRs" },
		"ref":      func(b *PaidUTXOBinding) { b.Saved.ExternalOrderID += "b" },
		"receiver": func(b *PaidUTXOBinding) { b.Saved.Address += "q" },
		"amount":   func(b *PaidUTXOBinding) { b.Saved.Amount = "0.00000501" },
		"atoms":    func(b *PaidUTXOBinding) { b.Saved.AmountRaw = &wrongRaw },
		"usd":      func(b *PaidUTXOBinding) { b.Saved.Money = "0.51" },
		"network":  func(b *PaidUTXOBinding) { b.Saved.Network = &wrongNetwork },
		"method":   func(b *PaidUTXOBinding) { b.Saved.TradeType = "litecoin.ltc" },
		"contract": func(b *PaidUTXOBinding) { b.Saved.PaymentContract = &wrongContract },
		"scale":    func(b *PaidUTXOBinding) { b.Saved.Decimals = &digits },
	} {
		t.Run(name, func(t *testing.T) {
			b := v.binding
			change(&b)
			if c, err := d.Verify(b); err == nil || c != (PaidUTXOCredit{}) {
				t.Fatal("accepted inconsistent binding")
			}
		})
	}
	for name, changes := range map[string]map[string]any{
		"status": {"status": 1}, "scale": {"decimals": "8"}, "vout number": {"vout": 0},
		"leading zero": {"vout": "00"}, "overflow": {"vout": "4294967296"}, "negative": {"vout": "-1"},
		"swapped output": {"vout": "1"}, "wrong event": {"event_id": "other"},
		"double hash": {"tx_hash": strings.Repeat("b", 64)}, "noncanonical": {"actual_amount": "0.0000050"},
		"inconsistent raw": {"actual_amount_raw": "501"}, "wrong type": {"amount": "0.5"},
		"testnet": {"network": "bitcoin:regtest"}, "asset": {"crypto": "LTC"}, "extra": {"extra": nil},
		"bad checksum": {"token": v.binding.Saved.Address[:41] + "q"},
	} {
		t.Run("wire "+name, func(t *testing.T) {
			m := strictPacket(v.Body)
			for k, x := range changes {
				m[k] = x
			}
			b, _ := json.Marshal(m)
			if _, err := ReadPaidUTXO(utxoPost(b)); err == nil {
				t.Fatal("unexpected accepted wire")
			}
		})
	}
	for _, body := range [][]byte{append([]byte(`{"vout":"0",`), v.Body[1:]...), append(append([]byte(nil), v.Body...), []byte("{}")...), bytes.Repeat([]byte(" "), 4097)} {
		if _, err := ReadPaidUTXO(utxoPost(body)); err == nil {
			t.Fatal("ambiguous or oversized body")
		}
	}
	// A coherent but changed outpoint must still fail the signature.
	m := strictPacket(v.Body)
	m["vout"] = "2"
	m["event_id"] = "bitcoin:main:" + strings.Repeat("a1", 32) + ":2"
	b, _ := json.Marshal(m)
	altered, err := ReadPaidUTXO(utxoPost(b))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = altered.Verify(v.binding); err == nil {
		t.Fatal("modified signed output accepted")
	}
}

func TestPaidUTXOReceiptBoundary(t *testing.T) {
	v := utxoVectors(t)[0]
	cfg := PaidUTXOHandlerConfig{HTTPSAuthority: "merchant.example.test", Path: "/paid", ProjectID: utxoProject}
	if _, err := NewPaidUTXOHandler(cfg); err == nil {
		t.Fatal("missing store")
	}
	calls := 0
	cfg.LookupSaved = func(_ context.Context, p, id string) (PaidUTXOBinding, error) {
		if p != utxoProject || id != v.binding.Saved.TradeID {
			return PaidUTXOBinding{}, errors.New("not found")
		}
		return v.binding, nil
	}
	cfg.CommitPaid = func(_ context.Context, c PaidUTXOCredit) (PaidUTXOCommitReceipt, error) {
		calls++
		receipt := PaidUTXOCommitReceipt{Credit: c, Kind: PaidV1CommitNew, EffectCount: 1}
		switch calls {
		case 1:
			return receipt, errors.New("unknown commit")
		case 2:
			receipt.EffectCount = 0
		case 3:
			receipt.EffectCount = 2
		case 4:
			receipt.Kind = 0
		case 5:
			receipt.Credit.KeyVersion++
		case 6:
			receipt.Credit.WireSHA256 = ""
		case 7:
			receipt.Credit.Vout++
		case 8:
			receipt.Kind = PaidV1CommitExactReplay
		}
		return receipt, nil
	}
	handler, err := NewPaidUTXOHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	check := func(r *http.Request, status int) {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status || w.Body.Len() != 0 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("got %d want %d", w.Code, status)
		}
	}
	for _, edit := range []func(*http.Request){
		func(r *http.Request) { r.TLS = nil }, func(r *http.Request) { r.TLS.ServerName = "other.example.test" },
		func(r *http.Request) { r.Host = "other.example.test" }, func(r *http.Request) { r.RequestURI = "/different" },
	} {
		r := utxoPost(v.Body)
		edit(r)
		check(r, 404)
	}
	r := utxoPost(v.Body)
	r.Header.Set("Content-Encoding", "gzip")
	check(r, 400)
	r = utxoPost(v.Body)
	r.Header.Add("Content-Type", "application/json")
	check(r, 400)
	r = utxoPost(v.Body)
	r.ContentLength--
	check(r, 400)
	check(utxoPost(bytes.Replace(v.Body, []byte("40538bbd"), []byte("a0538bbd"), 1)), 404)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	check(utxoPost(v.Body).WithContext(ctx), 503)
	if calls != 0 {
		t.Fatal("rejected request reached credit")
	}
	for _, status := range []int{503, 503, 503, 503, 503, 503, 503, 200, 200} {
		check(utxoPost(v.Body), status)
	}
}
