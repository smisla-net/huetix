package utxo

import (
	"errors"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

func TestBoundReceiverRejectsWrongNetworkBeforeStorage(t *testing.T) {
	for _, p := range []struct{ network, hrp, other string }{
		{"bitcoin:main", "bc", "ltc"}, {"litecoin:main", "ltc", "bc"},
	} {
		rail := &Rail{network: p.network, hrp: p.hrp}
		intent := orderstore.Intent{ExternalOrderID: "merchant-bound", PriceUSD: "0.50"}
		expected := ExpectedReceiver{ProjectID: fixtureProject("a"), Network: p.network, Address: fixtureAddress(t, p.hrp, 42), CallbackVersion: 7}
		for _, mutate := range []func(*ExpectedReceiver){
			func(e *ExpectedReceiver) { e.Network = "bitcoin:regtest" },
			func(e *ExpectedReceiver) { e.Address = fixtureAddress(t, p.other, 42) },
			func(e *ExpectedReceiver) { e.Address = e.Address[:len(e.Address)-1] + "!" },
			func(e *ExpectedReceiver) { e.ProjectID = "" },
			func(e *ExpectedReceiver) { e.CallbackVersion = 0 },
		} {
			wrong := expected
			mutate(&wrong)
			// No DB is installed. Invalid inputs may not even begin a transaction.
			got, issued, err := rail.CreateBound(t.Context(), expected.ProjectID, intent, fixtureAuthorize(expected.ProjectID), wrong)
			if !errors.Is(err, orderstore.ErrInvalid) || issued || got != (Invoice{}) {
				t.Fatalf("%s accepted malformed expectation", p.network)
			}
		}
	}
}
