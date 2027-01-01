package settlement

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func vector() (Event, Order) {
	e := Event{Key: Key{56, "0x" + strings.Repeat("11", 32), 1}, Contract: USDT, Recipient: "0x" + strings.Repeat("22", 20), RawAmount: "12310000000000000000", BlockHeight: 120, BlockTime: 1700000000}
	o := Order{ProjectID: "shop-a", TradeID: "trade-a", ExternalID: "demo-42", ChainID: 56, Contract: USDT, Recipient: e.Recipient, RawAmount: e.RawAmount, PriceUSD: "12.30", FinalUSDT: "12.31", Policy: Cent, FirstHeight: 110, CreatedAt: time.Unix(1700000000, 0), ExpiresAt: time.Unix(1700001200, 0), State: Waiting, Callback: Snapshot{"https://a.example/callback", "key-a", "v1"}}
	return e, o
}

func TestStableOrdinalID(t *testing.T) {
	e, _ := vector()
	id, err := e.Key.ID()
	if err != nil || id != "9f6ebb30defd7eea896b9b6124dc51bf0b482f2d3d263a3485a0a733c907d0db" {
		t.Fatal(id, err)
	}
	k := e.Key
	k.Ordinal++
	id2, _ := k.ID()
	if id == id2 {
		t.Fatal("second receipt ordinal collapsed")
	}
	k = e.Key
	k.ChainID = 1
	if _, err = k.ID(); err == nil {
		t.Fatal("foreign chain")
	}
}

func TestMatchHistoricalWindows(t *testing.T) {
	e, o := vector()
	cases := []struct {
		name string
		edit func(*Event, *Order)
		want Disposition
	}{
		{"start second", func(e *Event, o *Order) {}, Booked},
		{"prior second", func(e *Event, o *Order) { e.BlockTime-- }, Unmatched},
		{"exclusive expiry", func(e *Event, o *Order) { e.BlockTime += 1200 }, Unmatched},
		{"first watched height", func(e *Event, o *Order) { e.BlockHeight = o.FirstHeight }, Booked},
		{"older height", func(e *Event, o *Order) { e.BlockHeight = o.FirstHeight - 1 }, Unmatched},
		{"timely expired", func(e *Event, o *Order) { o.State = Expired }, Booked},
		{"cancelled preserved", func(e *Event, o *Order) { o.State = Cancelled }, CancelledOrder},
		{"second independent receipt after paid", func(e *Event, o *Order) { e.Key.Ordinal++; o.State = Paid }, AlreadyPaid},
		{"legacy fractional start", func(e *Event, o *Order) {
			o.Policy = LegacyWholeSecond
			o.CreatedAt = o.CreatedAt.Add(850 * time.Millisecond)
		}, LegacyBoundary},
		{"legacy complete second", func(e *Event, o *Order) {
			o.Policy = LegacyWholeSecond
			o.CreatedAt = o.CreatedAt.Add(850 * time.Millisecond)
			e.BlockTime++
		}, Booked},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev, ord := e, o
			tc.edit(&ev, &ord)
			r, _, err := Match(ev, ord.ProjectID, []Order{ord})
			if err != nil || r.Disposition != tc.want {
				t.Fatal(r.Disposition, err)
			}
		})
	}
	newer := o
	newer.TradeID = "trade-a2"
	newer.CreatedAt = o.ExpiresAt.Add(5 * time.Minute)
	newer.ExpiresAt = newer.CreatedAt.Add(20 * time.Minute)
	o.State = Expired
	for _, tc := range []struct {
		when  uint64
		which string
	}{{1700000010, o.TradeID}, {uint64(newer.CreatedAt.Unix()) + 30, newer.TradeID}} {
		ev := e
		ev.BlockTime = tc.when
		r, _, err := Match(ev, "shop-a", []Order{o, newer})
		if err != nil || r.TradeID != tc.which || r.Disposition != Booked {
			t.Fatal(r, err)
		}
	}
	other := o
	other.TradeID = "other"
	r, _, err := Match(e, o.ProjectID, []Order{o, other})
	if err != nil || r.Disposition != Ambiguous {
		t.Fatal(r, err)
	}
	for _, raw := range []string{"12309999999999999999", "12310000000000000001", "0"} {
		ev := e
		ev.RawAmount = raw
		r, _, err := Match(ev, o.ProjectID, nil)
		if err != nil || r.Disposition != Unmatched {
			t.Fatal(raw, r, err)
		}
	}
	if _, _, err := Match(e, "shop-b", []Order{o}); !errors.Is(err, ErrInvalid) {
		t.Fatal("cross-project candidate")
	}
	bad := e
	bad.Contract = "0x" + strings.Repeat("00", 20)
	if _, _, err := Match(bad, "shop-a", []Order{o}); !errors.Is(err, ErrInvalid) {
		t.Fatal("non-USDT matched")
	}
}

// The fake exercises transaction sequencing. See postgres_test.go for locking and recovery.
type fake struct {
	event                                     Event
	order                                     Order
	result                                    *Result
	box                                       *Outbox
	failComplete, unknownBefore, unknownAfter bool
	freshCalls                                int
}

func (f *fake) InTx(_ context.Context, fn func(Tx) error) error {
	tmp := *f
	if err := fn(&tmp); err != nil {
		return err
	}
	if f.unknownBefore {
		return ErrUnknownCommit
	}
	*f = tmp
	if f.unknownAfter {
		return ErrUnknownCommit
	}
	return nil
}
func (f *fake) FreshOutcome(_ context.Context, k Key) (Result, bool, error) {
	f.freshCalls++
	if f.result == nil {
		return Result{}, false, nil
	}
	return *f.result, true, nil
}
func (f *fake) LockInbox(context.Context, Key) (Event, *Result, error) { return f.event, f.result, nil }
func (f *fake) LockOrders(context.Context, Event) (string, []Order, error) {
	return f.order.ProjectID, []Order{f.order}, nil
}
func (f *fake) StagePaid(_ context.Context, e Event, o Order, b Outbox) error {
	if f.box != nil || f.order.TradeID != o.TradeID {
		return errors.New("duplicate")
	}
	f.order.State = Paid
	f.box = &b
	return nil
}
func (f *fake) FrozenKey(context.Context, Order) ([]byte, error) { return []byte("synthetic-key"), nil }
func (f *fake) CompleteInbox(_ context.Context, r Result) error {
	if f.failComplete {
		return errors.New("rollback")
	}
	f.result = &r
	return nil
}
func TestSettleRecoveryAndFreeze(t *testing.T) {
	e, o := vector()
	db := &fake{event: e, order: o}
	ctx := context.Background()
	calls := 0
	bytes := []byte("signed immutable example")
	sign := func(ctx context.Context, ev Event, ord Order, secret []byte) ([]byte, error) {
		calls++
		if ev != e || ord.Callback != o.Callback {
			t.Fatal("source/snapshot drift")
		}
		return bytes, nil
	}
	db.failComplete = true
	if _, err := Settle(ctx, db, e.Key, sign); err == nil || db.box != nil || db.order.State != Waiting || db.result != nil {
		t.Fatal("partial durable write")
	}
	db.failComplete = false
	db.unknownBefore = true
	if _, err := Settle(ctx, db, e.Key, sign); !errors.Is(err, ErrUnknownCommit) || db.freshCalls != 1 || db.result != nil {
		t.Fatal("absent reconciliation is not rollback")
	}
	db.unknownBefore = false
	db.unknownAfter = true
	r, err := Settle(ctx, db, e.Key, sign)
	if err != nil || r.Disposition != Booked || db.freshCalls != 2 || db.box == nil || db.order.State != Paid {
		t.Fatal(r, err)
	}
	want := string(bytes)
	bytes[0] = 'X'
	db.order.Callback = Snapshot{"https://new.example/callback", "key-a", "v2"}
	c := calls
	db.unknownAfter = false
	r, err = Settle(ctx, db, e.Key, sign)
	if err != nil || r.Disposition != Booked || calls != c || db.box.Snapshot != o.Callback || string(db.box.SignedBody) != want {
		t.Fatal("resigned or rerouted on replay")
	}
}

func TestExactSavedRaw(t *testing.T) {
	for _, tc := range []struct {
		dec, raw string
		want     bool
	}{
		{"12.310000000000000000", "12310000000000000000", true}, {"0.000000000000000001", "1", true},
		{"12.31", "12310000000000000001", false}, {"12.3100000000000000009", "12310000000000000000", false},
		{"1e-18", "1", false}, {"+1", "1000000000000000000", false}, {"", "1", false},
	} {
		if sameSavedUnits(tc.dec, tc.raw) != tc.want {
			t.Fatal(tc)
		}
	}
}
