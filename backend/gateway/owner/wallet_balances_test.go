package owner

import (
	"encoding/json"
	"testing"
)

func TestWalletConfirmedAddressBalance(t *testing.T) {
	for _, tc := range []struct {
		name, coin, body, want string
	}{
		{"archive", "LTC", `{"address":"example","chain_stats":{"funded_txo_sum":123456780,"spent_txo_sum":3000000,"funded_txo_sum_str":"123456780","spent_txo_sum_str":"3000000"},"mempool_stats":{"funded_txo_sum":80000000,"spent_txo_sum":0}}`, "1.2045678"},
		{"zero", "LTC", `{"address":"example","chain_stats":{"funded_txo_sum":2,"spent_txo_sum":2}}`, "0"},
		{"exact integers", "LTC", `{"address":"example","chain_stats":{"funded_txo_sum":9007199254740993,"spent_txo_sum":9007199254740992}}`, "0.00000001"},
		{"bitcoin", "BTC", `{"address":"example","chain_stats":{"funded_txo_sum":200000000,"spent_txo_sum":0}}`, "2"},
		{"other address", "LTC", `{"address":"other","chain_stats":{"funded_txo_sum":10,"spent_txo_sum":1}}`, ""},
		{"unconfirmed only", "LTC", `{"address":"example","mempool_stats":{"funded_txo_sum":10,"spent_txo_sum":0}}`, ""},
		{"missing funded", "LTC", `{"address":"example","chain_stats":{"spent_txo_sum":0}}`, ""},
		{"null spent", "LTC", `{"address":"example","chain_stats":{"funded_txo_sum":10,"spent_txo_sum":null}}`, ""},
		{"negative spent", "LTC", `{"address":"example","chain_stats":{"funded_txo_sum":9223372036854775807,"spent_txo_sum":-1}}`, ""},
		{"overspent", "LTC", `{"address":"example","chain_stats":{"funded_txo_sum":100,"spent_txo_sum":101}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := walletBalance{Address: "example", Amounts: make(map[string]string)}
			var reply confirmedAddressBalance
			if err := json.Unmarshal([]byte(tc.body), &reply); err != nil {
				t.Fatal(err)
			}
			w.applyConfirmed(tc.coin, reply)
			if tc.want == "" {
				if len(w.Amounts) != 0 {
					t.Fatalf("unexpected balance: %v", w.Amounts)
				}
			} else if len(w.Amounts) != 1 || w.Amounts[tc.coin] != tc.want {
				t.Fatalf("got %v, want %s %s", w.Amounts, tc.want, tc.coin)
			}
		})
	}
}
