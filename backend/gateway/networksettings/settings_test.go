package networksettings

import (
	"bytes"
	"database/sql"
	"strings"
	"testing"
)

func TestProviderScope(t *testing.T) {
	key := strings.Repeat("a", 32)
	for _, tc := range []struct {
		name, value string
		ok          bool
	}{
		{Ethereum, "https://eth.example.org/v2/token", true}, {Ethereum, "https://localhost/test", false},
		{Ethereum, "https://192.168.0.1/key", false}, {Ethereum, "http://rpc.example.org", false},
		{TRON, key, true}, {TON, key, true}, {TON, key + "\n", false}, {TRON, "", false}, {"other", key, false},
	} {
		if Valid(tc.name, tc.value) != tc.ok {
			t.Errorf("unexpected shape for %s", tc.name)
		}
	}
	s, err := New(&sql.DB{}, bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	sealed := s.aead.Seal(nil, nil, []byte(key), purpose(TRON, 1))
	if bytes.Contains(sealed, []byte(key)) {
		t.Fatal("cleartext")
	}
	for _, p := range [][]byte{purpose(TON, 1), purpose(TRON, 2)} {
		if _, err := s.aead.Open(nil, nil, sealed, p); err == nil {
			t.Fatal("credential moved across chain or version")
		}
	}
}
