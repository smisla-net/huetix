package orderstore

import (
	"errors"
	"math/big"
	"testing"
)

func TestTRONExactAmountAllocation(t *testing.T) {
	for _, tc := range []struct{ price, rate, want string }{
		{"1.00", "8", "13"},
		{"1.00", "8.00000000000000000000000000000001", "12"},
		{"1.00", "7.99999999999999999999999999999999", "13"},
		{"0.01", "100", "1"},
		{"1.00", "0.3", "333"},
	} {
		got, err := TRONBaseCents(tc.price, tc.rate)
		if err != nil || got.String() != tc.want {
			t.Fatalf("%s / %s: got %v, %v; want %s", tc.price, tc.rate, got, err, tc.want)
		}
	}
	for _, rate := range []string{"0", "-1", "1e-10", "+1", "1/2", "NaN"} {
		if _, err := TRONBaseCents("1.00", rate); !errors.Is(err, ErrInvalid) {
			t.Errorf("invalid rate %q accepted: %v", rate, err)
		}
	}
	base := big.NewInt(13)
	for _, method := range []string{"usdt.trc20", "tron.trx"} {
		if raw, err := TRONPayableRaw(method, base, 100); err != nil || raw != "1130000" {
			t.Errorf("%s: got %q, %v", method, raw, err)
		}
	}
	if base.Int64() != 13 {
		t.Error("allocation mutated base")
	}
	if _, err := TRONPayableRaw("usdc.trc20", base, 0); !errors.Is(err, ErrInvalid) {
		t.Error("deprecated method unexpectedly payable")
	}
	if _, err := TRONPayableRaw("tron.trx", big.NewInt(922337203685477), 1); !errors.Is(err, ErrAmountCapacity) {
		t.Error("native int64 overflow accepted")
	}
	if _, err := TRONPayableRaw("usdt.trc20", new(big.Int).Lsh(big.NewInt(1), 256), 0); !errors.Is(err, ErrAmountCapacity) {
		t.Error("USDT uint256 overflow accepted")
	}
	if _, err := TRONPayableRaw("usdt.trc20", base, 101); !errors.Is(err, ErrInvalid) {
		t.Error("allocation exceeded contractual limit")
	}
}
