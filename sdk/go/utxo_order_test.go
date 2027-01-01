package merchant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func utxoInput(v utxoVector) UTXOOrderInput {
	o := v.binding.Saved
	return UTXOOrderInput{ProjectID: v.binding.ProjectID, CallbackVersion: v.binding.KeyVersion,
		Network: *o.Network, Address: o.Address, ExternalOrderID: o.ExternalOrderID, Money: o.Money}
}

func boundReply(t *testing.T, v utxoVector, in UTXOOrderInput, status int, change func(map[string]any)) *http.Response {
	t.Helper()
	packet := strictPacket(v.Order)
	d := packet["data"].(map[string]any)
	d["verified_receiver"] = map[string]any{"project_id": in.ProjectID, "callback_version": strconv.FormatInt(in.CallbackVersion, 10)}
	// The historical wire vector used the same synthetic six-block interval
	// for both networks. A newly issued LTC invoice has 24 eligible blocks.
	if in.Network == "litecoin:main" {
		d["last_eligible_height"] = 960018
	}
	if change != nil {
		change(d)
	}
	packet["code"] = status
	raw, err := json.Marshal(packet)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(raw)), ContentLength: int64(len(raw))}
}

func TestUTXOBoundCreateCheckoutReplayAndWebhook(t *testing.T) {
	for _, v := range utxoVectors(t) {
		in := utxoInput(v)
		c, err := NewClient("https://checkout.example.test", fixtureBearer(1))
		if err != nil {
			t.Fatal(err)
		}
		var sent string
		calls := 0
		c.http.Transport = utxoTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			body, err := io.ReadAll(r.Body)
			if err != nil || r.Method != "POST" || r.URL.Path != orderPath || r.URL.RawQuery != "" ||
				r.Header.Get("Authorization") != "Bearer "+fixtureBearer(1) {
				t.Fatal("wrong request")
			}
			m := strictPacket(body)
			if len(m) != 9 || m["expected_project_id"] != in.ProjectID || m["expected_network"] != in.Network ||
				m["expected_address"] != in.Address || m["expected_callback_version"] != "7" ||
				m["trade_type"] != v.binding.Saved.TradeType || m["payment_contract"] != *v.binding.Saved.PaymentContract ||
				m["money"] != in.Money || m["external_order_id"] != in.ExternalOrderID || m["fiat"] != "USD" {
				t.Fatal("changed merchant intent")
			}
			if calls == 1 {
				sent = string(body)
				return boundReply(t, v, in, 201, nil), nil
			}
			if sent != string(body) {
				t.Fatal("replay changed POST")
			}
			return boundReply(t, v, in, 200, nil), nil
		})
		got, err := c.CreateUTXOOrder(context.Background(), in)
		url, ready := got.FreshCheckout()
		if err != nil || !ready || url != v.binding.Saved.PaymentURL || got.ProjectID != in.ProjectID || got.CallbackVersion != 7 ||
			got.Saved.Address != in.Address || *got.Saved.AmountRaw != *v.binding.Saved.AmountRaw {
			t.Fatalf("bound creation: %v", err)
		}
		replay, err := c.CreateUTXOOrder(context.Background(), in)
		if url, ok := replay.FreshCheckout(); err != nil || replay.Saved.TradeID != got.Saved.TradeID || replay.Saved.Created == nil ||
			*replay.Saved.Created || url != "" || ok || calls != 2 {
			t.Fatal("replay became a fresh checkout")
		}
		// A saved guarded order feeds the real signature verifier unchanged.
		d, err := ReadPaidUTXO(utxoPost(v.Body))
		if err != nil {
			t.Fatal(err)
		}
		credit, err := d.Verify(PaidUTXOBinding{ProjectID: got.ProjectID, KeyVersion: got.CallbackVersion, SigningKey: v.binding.SigningKey, Saved: got.Saved})
		if err != nil || credit.AmountRaw != *got.Saved.AmountRaw || credit.Network != in.Network {
			t.Fatalf("paid binding: %v", err)
		}
	}
}

func TestUTXOBoundRefusesChangedWireAndNoFallback(t *testing.T) {
	vectors := utxoVectors(t)
	v := vectors[0]
	in := utxoInput(v)
	in.CallbackVersion = 9007199254740993
	c, err := NewClient("https://checkout.example.test", fixtureBearer(1))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for name, mutate := range map[string]func(map[string]any){
		"absent acknowledgement": func(d map[string]any) { delete(d, "verified_receiver") },
		"other project":          func(d map[string]any) { d["verified_receiver"].(map[string]any)["project_id"] = utxoOtherProject },
		"rotated": func(d map[string]any) {
			d["verified_receiver"].(map[string]any)["callback_version"] = "9007199254740992"
		},
		"numeric version": func(d map[string]any) { d["verified_receiver"].(map[string]any)["callback_version"] = 7 },
		"another receiver": func(d map[string]any) {
			other := strictPacket(vectors[1].Order)["data"].(map[string]any)
			d["address"], d["address_raw"], d["token"] = other["address"], other["address_raw"], other["token"]
		},
		"script":     func(d map[string]any) { d["address_raw"] = "0014" + strings.Repeat("aa", 20) },
		"checksum":   func(d map[string]any) { d["address"], d["token"] = in.Address[:41]+"x", in.Address[:41]+"x" },
		"network":    func(d map[string]any) { d["network"] = "litecoin:main" },
		"regtest":    func(d map[string]any) { d["network"] = "bitcoin:regtest" },
		"alias":      func(d map[string]any) { d["token"] = vectors[1].binding.Saved.Address },
		"raw amount": func(d map[string]any) { d["amount_raw"], d["actual_amount_raw"] = "501", "501" },
		"fraction":   func(d map[string]any) { d["actual_amount"] = "0.000005001" },
		"decimals":   func(d map[string]any) { d["decimals"] = 9 },
		"contract":   func(d map[string]any) { d["payment_contract"] = "litecoin-v1" },
		"method":     func(d map[string]any) { d["trade_type"] = "litecoin.ltc" },
		"foreign URL": func(d map[string]any) {
			d["payment_url"] = "https://other.example.test/pay/checkout/" + v.binding.Saved.TradeID
		},
		"depth":                 func(d map[string]any) { d["required_confirmations"] = 1 },
		"wrong window":          func(d map[string]any) { d["last_eligible_height"] = 960018 },
		"paid without evidence": func(d map[string]any) { d["status"] = 2; d["payment_state"] = "paid" },
		"memo":                  func(d map[string]any) { d["memo"] = "abc" },
		"status alias":          func(d map[string]any) { d["payment_state"] = "paid" },
		"amount type":           func(d map[string]any) { d["amount_raw"] = 500 },
	} {
		t.Run(name, func(t *testing.T) {
			before := n
			c.http.Transport = utxoTransport(func(*http.Request) (*http.Response, error) { n++; return boundReply(t, v, in, 201, mutate), nil })
			got, err := c.CreateUTXOOrder(context.Background(), in)
			var e *Error
			if !errors.As(err, &e) || !e.OutcomeUnknown || e.Kind != ProtocolError || got.Saved.PaymentURL != "" || n != before+1 {
				t.Fatalf("inconclusive POST exposed a link or retried: %v", err)
			}
		})
	}
	c.http.Transport = utxoTransport(func(*http.Request) (*http.Response, error) { t.Fatal("invalid request was sent"); return nil, nil })
	for _, change := range []func(*UTXOOrderInput){
		func(i *UTXOOrderInput) { i.CallbackVersion = 0 }, func(i *UTXOOrderInput) { i.Address = vectors[2].binding.Saved.Address },
		func(i *UTXOOrderInput) { i.ProjectID = "" }, func(i *UTXOOrderInput) { i.Money = "1.001" },
		func(i *UTXOOrderInput) { i.Network = "bitcoin:regtest" }, func(i *UTXOOrderInput) { i.Network = "usdt.bep20" },
	} {
		wrong := in
		change(&wrong)
		if _, err := c.CreateUTXOOrder(context.Background(), wrong); err == nil {
			t.Fatal("accepted invalid intent")
		}
	}
}

func TestUTXOGetValidatesTermsAndGuardedRetryKeepsState(t *testing.T) {
	v := utxoVectors(t)[0]
	in := utxoInput(v)
	c, err := NewClient("https://checkout.example.test", fixtureBearer(1))
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport = utxoTransport(func(r *http.Request) (*http.Response, error) {
		return boundReply(t, v, in, 200, func(d map[string]any) {
			if r.Method == "GET" {
				delete(d, "verified_receiver")
				d["address_raw"] = "0014" + strings.Repeat("bb", 20)
			}
			d["issue"] = "source_unavailable"
		}), nil
	})
	if o, err := c.GetOrder(context.Background(), in.ExternalOrderID); err == nil || o.PaymentURL != "" {
		t.Fatal("GET returned an inconsistent script")
	}
	replay, err := c.CreateUTXOOrder(context.Background(), in)
	if err != nil || replay.Issue != "source_unavailable" || replay.Saved.TradeID != v.binding.Saved.TradeID {
		t.Fatal("lost saved invoice")
	}
	if _, ok := replay.FreshCheckout(); ok {
		t.Fatal("offered unavailable invoice")
	}
}

func TestUTXOGenericRegtestCompatibility(t *testing.T) {
	// Match the same public programs as the stock buyer checkout tests.
	vectors := utxoVectors(t)
	for _, tc := range []struct {
		index                    int
		network, address, script string
	}{
		{0, "bitcoin:regtest", "bcrt1qv0338pkrh9hjke6z0vh8eukmwtzu67l5ecv877", "001463e31386c3b96f2b67427b2e7cf2db72c5cd7bf4"},
		{2, "litecoin:regtest", "rltc1qqqgjyv6y24n80zye42aueh0wluqpzg3nmxjwv5", "001400112233445566778899aabbccddeeff00112233"},
	} {
		v := vectors[tc.index]
		in := utxoInput(v)
		in.Network, in.Address = tc.network, tc.address
		client, err := NewClient("https://checkout.example.test", fixtureBearer(1))
		if err != nil {
			t.Fatal(err)
		}
		calls := 0
		client.http.Transport = utxoTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			status := 200
			if r.Method == "POST" {
				status = 201
			}
			return boundReply(t, v, in, status, func(d map[string]any) {
				delete(d, "verified_receiver")
				d["network"], d["address"], d["token"], d["address_raw"] = tc.network, tc.address, tc.address, tc.script
				if tc.index == 2 {
					d["last_eligible_height"] = 960018
				}
				if calls == 3 {
					d["trade_type"] = "usdt.bep20"
				}
			}), nil
		})
		input := CreateOrderInput{ExternalOrderID: in.ExternalOrderID, Money: in.Money, TradeType: v.binding.Saved.TradeType, PaymentContract: v.binding.Saved.PaymentContract}
		posted, err := client.CreateOrder(context.Background(), input)
		if err != nil || posted.Network == nil || *posted.Network != tc.network || posted.Address != tc.address {
			t.Fatalf("generic regtest POST: %v", err)
		}
		read, err := client.GetOrder(context.Background(), in.ExternalOrderID)
		if err != nil || read.Network == nil || *read.Network != tc.network || read.Address != tc.address {
			t.Fatalf("generic regtest GET: %v", err)
		}
		if bad, err := client.GetOrder(context.Background(), in.ExternalOrderID); err == nil || bad.PaymentURL != "" {
			t.Fatal("mixed method was accepted on GET")
		}
		if _, err := client.CreateUTXOOrder(context.Background(), in); err == nil || calls != 3 {
			t.Fatal("guarded mainnet client dispatched a regtest order")
		}
		body := strictPacket(v.Body)
		body["network"], body["token"] = tc.network, tc.address
		body["event_id"] = strings.Replace(body["event_id"].(string), *v.binding.Saved.Network, tc.network, 1)
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ReadPaidUTXO(utxoPost(raw)); err == nil {
			t.Fatal("test chain accepted by paid verifier")
		}
	}
}
