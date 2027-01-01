package main

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/smisla-net/huetix/sdk/go"
)

type answer struct {
	o   merchant.ManualFiatOrder
	err error
}

type fakeV2 struct {
	t     *testing.T
	want  merchant.ManualFiatCreateInput
	next  []answer
	calls []string
}

func (f *fakeV2) step(name string) (merchant.ManualFiatOrder, error) {
	f.t.Helper()
	f.calls = append(f.calls, name)
	if len(f.next) == 0 {
		f.t.Fatal("unexpected operation")
	}
	a := f.next[0]
	f.next = f.next[1:]
	return a.o, a.err
}

func (f *fakeV2) CreateOrder(_ context.Context, in merchant.ManualFiatCreateInput) (merchant.ManualFiatOrder, error) {
	if in != f.want {
		f.t.Fatal("different replay intent")
	}
	return f.step("POST")
}

func (f *fakeV2) GetOrder(_ context.Context, ref string) (merchant.ManualFiatOrder, error) {
	if ref != f.want.ExternalOrderID {
		f.t.Fatal("different read reference")
	}
	return f.step("GET")
}

const savedFixtureTrade = "HUETIXTESTORDER001"

func TestMerchantManualSmoke(t *testing.T) {
	in := merchant.ManualFiatCreateInput{ExternalOrderID: "synthetic-reference", Fiat: "JPY", Money: "201"}
	yes, no := true, false
	c := merchant.ManualFiatOrder{ExternalOrderID: in.ExternalOrderID, TradeID: savedFixtureTrade, TradeType: "usdt.bep20",
		CallbackProfile: merchant.ManualPaidV3Profile, PaymentURL: "https://synthetic.example/only-for-test",
		Created: &yes, Status: "waiting"}
	g, replay := c, c
	g.Created, g.Status = nil, "paid"
	replay.Created, replay.Status = &no, "paid"
	withStatus := func(o merchant.ManualFiatOrder, status merchant.ManualFiatStatus) merchant.ManualFiatOrder {
		o.Status = status
		return o
	}
	changedRead, changedReplay := g, replay
	changedRead.PaymentURL = "https://synthetic.example/changed"
	changedReplay.Recipient = "wrong-synthetic-recipient"
	transport := errors.New("synthetic transport outcome unknown")
	for _, tt := range []struct {
		name, mode string
		replies    []answer
		calls      []string
		wantErr    error
	}{
		{"read", "read", []answer{{o: g}}, []string{"GET"}, nil},
		{"check", "check", []answer{{o: c}, {o: g}, {o: replay}}, []string{"POST", "GET", "POST"}, nil},
		{"late confirmation", "check", []answer{{o: c}, {o: withStatus(g, merchant.ManualFiatExpired)}, {o: replay}}, []string{"POST", "GET", "POST"}, nil},
		{"ordinary expiry", "check", []answer{{o: c}, {o: withStatus(g, merchant.ManualFiatWaiting)}, {o: withStatus(replay, merchant.ManualFiatExpired)}}, []string{"POST", "GET", "POST"}, nil},
		{"paid to waiting", "check", []answer{{o: c}, {o: g}, {o: withStatus(replay, merchant.ManualFiatWaiting)}}, []string{"POST", "GET", "POST"}, stopCode("REPLAY_MISMATCH")},
		{"paid to expired", "check", []answer{{o: c}, {o: g}, {o: withStatus(replay, merchant.ManualFiatExpired)}}, []string{"POST", "GET", "POST"}, stopCode("REPLAY_MISMATCH")},
		{"paid to cancelled", "check", []answer{{o: c}, {o: g}, {o: withStatus(replay, merchant.ManualFiatCancelled)}}, []string{"POST", "GET", "POST"}, stopCode("REPLAY_MISMATCH")},
		{"existing", "check", []answer{{o: replay}}, []string{"POST"}, stopCode("REFERENCE_NOT_FRESH")},
		{"uncertain Create", "check", []answer{{err: transport}}, []string{"POST"}, transport},
		{"uncertain read", "check", []answer{{o: c}, {err: transport}}, []string{"POST", "GET"}, transport},
		{"changed readback", "check", []answer{{o: c}, {o: changedRead}}, []string{"POST", "GET"}, stopCode("READBACK_MISMATCH")},
		{"changed replay", "check", []answer{{o: c}, {o: g}, {o: changedReplay}}, []string{"POST", "GET", "POST"}, stopCode("REPLAY_MISMATCH")},
		{"new POST on replay", "check", []answer{{o: c}, {o: g}, {o: c}}, []string{"POST", "GET", "POST"}, stopCode("REPLAY_MISMATCH")},
		{"wrong method metadata", "read", []answer{{o: c}}, []string{"GET"}, stopCode("READBACK_MISMATCH")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeV2{t: t, want: in, next: tt.replies}
			_, got := smoke(context.Background(), f, tt.mode, in, savedFixtureTrade)
			if got != tt.wantErr || !slices.Equal(f.calls, tt.calls) || len(f.next) != 0 {
				t.Fatal("unexpected outcome or operations")
			}
		})
	}
}

func TestManualSmokeRequiresExplicitIsolatedCreate(t *testing.T) {
	var out, errOut bytes.Buffer
	if rc := run([]string{"check", "JPY", "201"}, func(key string) string {
		if key != "HUETIX_SDK_SMOKE_CREATE" {
			t.Fatal("read config before validating write opt-in")
		}
		return ""
	}, &out, &errOut); rc != 2 || out.Len() != 0 || errOut.Len() == 0 {
		t.Fatal("create without explicit isolated gate was not refused")
	}
}

func TestManualSmokeConfirmsProjectBeforeV2(t *testing.T) {
	const (
		origin = "https://synthetic.example"
		tokenA = "synthetic-token-a"
		tokenB = "synthetic-token-b"
		id     = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	in := merchant.ManualFiatCreateInput{ExternalOrderID: "synthetic-reference", Fiat: "JPY", Money: "201"}
	saved := merchant.ManualFiatOrder{
		ExternalOrderID: in.ExternalOrderID,
		TradeID:         savedFixtureTrade,
		TradeType:       "usdt.bep20",
		CallbackProfile: merchant.ManualPaidV3Profile,
		Original:        merchant.ExactFiatAmount{Currency: "JPY"},
		Status:          merchant.ManualFiatWaiting,
	}
	yes, no := true, false
	created, replayed := saved, saved
	created.Created, replayed.Created = &yes, &no
	for _, tt := range []struct {
		name, mode, project, token string
		proofErr                   error
		replies                    []answer
		steps                      []string
		exit                       int
	}{
		{"A read", "read", id, tokenA, nil, []answer{{o: saved}}, []string{"CONFIRM", "GET"}, 0},
		{"A check", "check", id, tokenA, nil, []answer{{o: created}, {o: saved}, {o: replayed}}, []string{"CONFIRM", "POST", "GET", "POST"}, 0},
		{"B read", "read", id, tokenB, &merchant.Error{Code: "project_not_confirmed", HTTPStatus: 404}, nil, []string{"CONFIRM"}, 1},
		{"B check", "check", id, tokenB, &merchant.Error{Code: "project_not_confirmed", HTTPStatus: 404}, nil, []string{"CONFIRM"}, 1},
		{"unavailable", "check", id, tokenA, &merchant.Error{Code: "connection_check_unavailable", HTTPStatus: 503}, nil, []string{"CONFIRM"}, 1},
		{"missing expected project", "check", "", tokenA, nil, nil, nil, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeV2{t: t, want: in, next: tt.replies}
			calls := 0
			load := func(gotOrigin, gotToken string) (func(context.Context, string) error, v2Client, error) {
				calls++
				if gotOrigin != origin || gotToken != tt.token {
					t.Fatal("client construction used different server configuration")
				}
				return func(_ context.Context, expected string) error {
					fake.calls = append(fake.calls, "CONFIRM")
					if expected != id {
						t.Fatal("project was not read from server configuration")
					}
					return tt.proofErr
				}, fake, nil
			}
			cfg := map[string]string{
				"HUETIX_CHECKOUT_ORIGIN":  origin,
				"HUETIX_ORDER_TOKEN":      tt.token,
				"HUETIX_EXPECTED_PROJECT": tt.project,
				"HUETIX_TEST_ORDER_REF":   in.ExternalOrderID,
				"HUETIX_TEST_TRADE_ID":    savedFixtureTrade,
				"HUETIX_SDK_SMOKE_CREATE": "isolated-test-only",
			}
			args := []string{tt.mode}
			if tt.mode == "check" {
				args = append(args, in.Fiat, in.Money)
			}
			var out, errOut bytes.Buffer
			rc := runWithClients(args, func(key string) string { return cfg[key] }, &out, &errOut, load)
			wantLoads := 1
			if tt.project == "" {
				wantLoads = 0
			}
			if rc != tt.exit || !slices.Equal(fake.calls, tt.steps) || len(fake.next) != 0 || calls != wantLoads {
				t.Fatal("unexpected project-check sequence or outcome")
			}
			if rc == 0 {
				if !strings.Contains(out.String(), `"status":"waiting"`) || errOut.Len() != 0 {
					t.Fatal("confirmed project did not reach MANUAL operation")
				}
			} else if out.Len() != 0 || (rc == 1 && !strings.HasPrefix(errOut.String(), "PROJECT_NOT_CONFIRMED:")) {
				t.Fatal("unconfirmed project produced a MANUAL result")
			}
		})
	}
}

func TestManualReadDoesNotReportAnotherInvoiceInTheConfirmedProject(t *testing.T) {
	const project = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	in := merchant.ManualFiatCreateInput{ExternalOrderID: "same-saved-external-reference"}
	f := &fakeV2{t: t, want: in}
	load := func(_ string, _ string) (func(context.Context, string) error, v2Client, error) {
		f.calls = append(f.calls, "LOAD")
		return func(_ context.Context, got string) error {
			if got != project {
				t.Fatal("wrong expected project")
			}
			f.calls = append(f.calls, "CONFIRM")
			return nil
		}, f, nil
	}
	cfg := map[string]string{
		"HUETIX_CHECKOUT_ORIGIN":  "https://synthetic.example",
		"HUETIX_ORDER_TOKEN":      "synthetic-read-token",
		"HUETIX_EXPECTED_PROJECT": project,
		"HUETIX_TEST_ORDER_REF":   in.ExternalOrderID,
	}
	var out, errOut bytes.Buffer
	run := func() int {
		out.Reset()
		errOut.Reset()
		return runWithClients([]string{"read"}, func(key string) string { return cfg[key] }, &out, &errOut, load)
	}
	for _, id := range []string{"", "12.30", savedFixtureTrade + "\n"} {
		cfg["HUETIX_TEST_TRADE_ID"] = id
		if rc := run(); rc != 2 || len(f.calls) != 0 || out.Len() != 0 ||
			!strings.HasPrefix(errOut.String(), "SAVED_ORDER_ID_REQUIRED:") {
			t.Fatal("invalid saved invoice identity permitted network handling")
		}
	}
	cfg["HUETIX_TEST_TRADE_ID"] = savedFixtureTrade
	f.next = []answer{{o: merchant.ManualFiatOrder{
		ExternalOrderID: in.ExternalOrderID, TradeID: "OtherSavedOrder001", TradeType: "usdt.bep20",
		CallbackProfile: merchant.ManualPaidV3Profile, Status: merchant.ManualFiatPaid,
		PaymentURL: "https://synthetic.example/pay/checkout/OtherSavedOrder001",
	}}}
	if rc := run(); rc != 1 || out.Len() != 0 ||
		!strings.HasPrefix(errOut.String(), "READBACK_MISMATCH:") ||
		!slices.Equal(f.calls, []string{"LOAD", "CONFIRM", "GET"}) || len(f.next) != 0 {
		t.Fatal("same-project different invoice produced a status, link or extra request")
	}
}
