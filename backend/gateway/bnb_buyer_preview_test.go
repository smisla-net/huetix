package gateway

import (
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
)

func TestNativeBuyerHintScope(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	ord := bnbPreviewOrder{trade: "one", project: "A", recipient: "A1", raw: "421", start: 20, version: 7, created: now.Add(-time.Second), expires: now.Add(time.Second), status: "expired"}
	hit := bnbsource.PreviewHit{Height: 20, Timestamp: uint64(now.Unix()), RawAmount: "421"}
	if got, ok := matchingBNBHint([]bnbPreviewOrder{ord}, hit); !ok || got != ord {
		t.Fatal("timely inclusion after expiry should match saved terms")
	}
	for _, change := range []func(*bnbPreviewOrder){func(k *bnbPreviewOrder) { k.expires = now }, func(k *bnbPreviewOrder) { k.created = now.Add(time.Second) }, func(k *bnbPreviewOrder) { k.raw = "42" }, func(k *bnbPreviewOrder) { k.start++ }, func(k *bnbPreviewOrder) { k.status = "paid" }} {
		k := ord
		change(&k)
		if _, ok := matchingBNBHint([]bnbPreviewOrder{k}, hit); ok {
			t.Fatal("unsafe payment hint", k)
		}
	}
	other := ord
	other.trade = "two"
	other.status = "cancelled"
	if _, ok := matchingBNBHint([]bnbPreviewOrder{ord, other}, hit); ok {
		t.Fatal("historical overlapping terminal order ignored")
	}
	o := bnbstore.Invoice{TradeID: ord.trade, ProjectID: "A", Method: "bsc.bnb", ChainID: 56, Recipient: "A1", CallbackProfile: bnbstore.NativeCallbackProfile, StartHeight: 20, CallbackVersion: 7, CreatedAt: ord.created, ExpiresAt: ord.expires, Status: "expired", Terms: bnbstore.NativeTerms{AmountPolicy: bnbstore.NativeAmountPolicy}, Amount: bnbstore.NativeAmount{PayableWei: "421"}}
	p := &bnbBuyerPreview{}
	p.current.Store(&bnbBuyerHint{ord, time.Now().Add(time.Second)})
	if !p.confirming(o) {
		t.Fatal("valid")
	}
	for _, change := range []func(*bnbstore.Invoice){func(k *bnbstore.Invoice) { k.TradeID = "two" }, func(k *bnbstore.Invoice) { k.ProjectID = "B" }, func(k *bnbstore.Invoice) { k.Recipient = "B1" }, func(k *bnbstore.Invoice) { k.Amount.PayableWei = "1" }, func(k *bnbstore.Invoice) { k.Status = "paid" }, func(k *bnbstore.Invoice) { k.Method = "bsc.usdt" }} {
		k := o
		change(&k)
		if p.confirming(k) {
			t.Fatal("different scope")
		}
	}
	p.current.Store(&bnbBuyerHint{ord, time.Now().Add(-time.Nanosecond)})
	if p.confirming(o) {
		t.Fatal("stale")
	}
	// The local DB recheck can consume the proof lifetime but cannot renew it.
	if h := newBNBBuyerHint([]bnbPreviewOrder{ord}, hit, now, now.Add(900*time.Millisecond)); h == nil || !h.until.Equal(now.Add(time.Second)) {
		t.Fatal("wrong verified deadline", h)
	}
	for _, a := range []time.Time{now.Add(-time.Nanosecond), now.Add(time.Second), now.Add(2 * time.Second)} {
		if h := newBNBBuyerHint([]bnbPreviewOrder{ord}, hit, now, a); h != nil {
			t.Fatal("unverified time or stale hint accepted", h)
		}
	}
}
