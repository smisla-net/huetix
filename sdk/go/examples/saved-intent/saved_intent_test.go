package savedintent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/sdk/go"
)

type bindingJournal struct {
	intent Intent
	binds  int
}

func (j *bindingJournal) Reserve(context.Context, Intent) (Intent, error) { return j.intent, nil }

func (j *bindingJournal) Bind(_ context.Context, i Intent, got Binding) (Binding, error) {
	if i != j.intent || got.Intent != i {
		return Binding{}, ErrBindingRefused
	}
	j.binds++
	return got, nil
}

func TestFreshBindingNeedsIndependentExactGeneration(t *testing.T) {
	ctx := context.Background()
	j := &bindingJournal{intent: Intent{
		CheckoutOrigin: "https://checkout.example.test", ProjectID: "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ExternalOrderID: "known-local-order", USDPrice: "12.30", SigningKeyVersion: 7,
	}}
	p, err := Prepare(ctx, j, j.intent)
	if err != nil {
		t.Fatal(err)
	}
	const trade = "ABCDEFGHIJKLMNOPQR"
	now := time.Unix(200, 0)
	created, replayed := true, false
	chain := int64(56)
	token := Token
	sdk := merchant.Order{
		ExternalOrderID: j.intent.ExternalOrderID, TradeID: trade, PaymentURL: j.intent.CheckoutOrigin + "/pay/checkout/" + trade,
		TradeType: Method, Fiat: "USD", Crypto: "USDT", RateUnit: "USD/USDT",
		ChainID: &chain, TokenContract: &token, Address: "0x1111111111111111111111111111111111111111",
		ExpiredAt: now.Unix() + 600, Status: merchant.Waiting, Money: "12.30", Amount: "12.30", Rate: "1",
	}
	called := 0
	var proofOK bool
	verify := func(_ context.Context, b Binding) error {
		called++
		if b.Intent == j.intent && b.TradeID == trade && b.SigningKeyVersion == 7 && proofOK {
			return nil
		}
		return ErrBindingRefused
	}
	sdk.Created = &replayed
	if _, err := p.recordNew(ctx, sdk, verify); !errors.Is(err, ErrBindingRefused) || called != 0 || j.binds != 0 {
		t.Fatal("unbound replay reached binding verification")
	}
	sdk.Created = &created
	if _, err := p.recordNew(ctx, sdk, verify); !errors.Is(err, ErrBindingRefused) || called != 1 || j.binds != 0 {
		t.Fatal("fresh 201 alone established binding")
	}
	proofOK = true
	bound, err := p.recordNew(ctx, sdk, verify)
	if err != nil || called != 2 || j.binds != 1 {
		t.Fatal("verified exact binding not saved")
	}
	sdk.Created = nil
	unboundRead, err := Inspect(j.intent, nil, sdk, now)
	if err != nil || unboundRead.Bound || unboundRead.Link != "" {
		t.Fatal("unbound GET issued a link")
	}
	knownRead, err := Inspect(j.intent, &bound, sdk, now)
	if err != nil || !knownRead.Bound || knownRead.Link != sdk.PaymentURL {
		t.Fatal("exact known GET did not return payable checkout")
	}
	sdk.Status = merchant.Paid
	paidRead, err := Inspect(j.intent, &bound, sdk, now)
	if err != nil || paidRead.Link != "" {
		t.Fatal("closed order exposed a new payment link")
	}
}

type restartReader struct {
	project, reference string
	order              merchant.Order
	projectErr, getErr error
	afterProject       func()
	afterGet           func()
	calls              []string
}

func (f *restartReader) ConfirmProject(_ context.Context, project string) error {
	f.calls = append(f.calls, "project")
	if project != f.project {
		return ErrReadback
	}
	if f.afterProject != nil {
		f.afterProject()
	}
	return f.projectErr
}

func (f *restartReader) GetOrder(_ context.Context, reference string) (merchant.Order, error) {
	f.calls = append(f.calls, "get")
	if reference != f.reference {
		return merchant.Order{}, ErrReadback
	}
	if f.afterGet != nil {
		f.afterGet()
	}
	return f.order, f.getErr
}

func TestReadSavedAfterUnknownOnlyConfirmsAndReads(t *testing.T) {
	saved := Intent{
		CheckoutOrigin: "https://checkout.example.test", ProjectID: "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ExternalOrderID: "a-retained-local-reference", USDPrice: "12.30", SigningKeyVersion: 7,
	}
	const trade = "ABCDEFGHIJKLMNOPQR"
	chain, token := int64(56), Token
	order := merchant.Order{
		ExternalOrderID: saved.ExternalOrderID, TradeID: trade, PaymentURL: saved.CheckoutOrigin + "/pay/checkout/" + trade,
		TradeType: Method, Fiat: "USD", Crypto: "USDT", RateUnit: "USD/USDT",
		ChainID: &chain, TokenContract: &token, Address: "0x1111111111111111111111111111111111111111",
		ExpiredAt: 800, Status: merchant.Waiting, Money: "12.30", Amount: "12.30", Rate: "1",
	}
	known, ok := bindingFrom(saved, order)
	if !ok {
		t.Fatal("fixture binding was invalid")
	}
	foreign := known
	foreign.Intent.ProjectID = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	wrongTrade := order
	wrongTrade.TradeID = "QRSTUVWXYZABCDEFGH"
	wrongTrade.PaymentURL = saved.CheckoutOrigin + "/pay/checkout/" + wrongTrade.TradeID
	refused := errors.New("project denied")
	gone := errors.New("order read unavailable")
	for _, test := range []struct {
		name                    string
		binding                 *Binding
		order                   merchant.Order
		projectErr, getErr, err error
		cancelAfterProject      bool
		expiresWhileReading     bool
		wantCalls               string
		wantBound, wantLink     bool
	}{
		{name: "lost response, unbound observation", order: order, wantCalls: "project,get"},
		{name: "retained binding", binding: &known, order: order, wantCalls: "project,get", wantBound: true, wantLink: true},
		{name: "foreign stored intent", binding: &foreign, order: order, err: ErrReadback},
		{name: "project refused", order: order, projectErr: refused, err: refused, wantCalls: "project"},
		{name: "read refused", order: order, getErr: gone, err: gone, wantCalls: "project,get"},
		{name: "wrong trade for same reference", binding: &known, order: wrongTrade, err: ErrReadback, wantCalls: "project,get"},
		{name: "session canceled after project check", order: order, cancelAfterProject: true, err: context.Canceled, wantCalls: "project"},
		{name: "already expired by readback", binding: &known, order: order, expiresWhileReading: true, wantCalls: "project,get", wantBound: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reader := restartReader{project: saved.ProjectID, reference: saved.ExternalOrderID,
				order: test.order, projectErr: test.projectErr, getErr: test.getErr}
			if test.cancelAfterProject {
				reader.afterProject = cancel
			}
			clock := int64(799)
			if test.expiresWhileReading {
				reader.afterGet = func() { clock = order.ExpiredAt }
			}
			got, err := readSaved(ctx, &reader, saved, test.binding, func() time.Time { return time.Unix(clock, 0) })
			if !errors.Is(err, test.err) || strings.Join(reader.calls, ",") != test.wantCalls {
				t.Fatal("unexpected proof/read sequence or outcome")
			}
			if got.Bound != test.wantBound || (got.Link != "") != test.wantLink || (test.wantLink && got.Link != order.PaymentURL) {
				t.Fatal("readback exposed or omitted the exact previously bound link")
			}
			if (test.err == nil && got.Status != merchant.Waiting) || (test.err != nil && got != (Readback{})) {
				t.Fatal("readback returned unexpected status for this outcome")
			}
		})
	}
}
