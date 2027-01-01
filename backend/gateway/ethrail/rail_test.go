package ethrail

import "testing"

func TestRecipient(t *testing.T) {
	const want = "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed"
	raw, display, e := Recipient(want)
	if e != nil || display != want {
		t.Fatalf("%s %v", display, e)
	}
	if _, d, e := Recipient(raw); e != nil || d != want {
		t.Fatal(d, e)
	}
	for _, s := range []string{"0x5AAeb6053F3E94C9b9A09f33669435E7Ef1BeAed", USDTContract, "0x0000000000000000000000000000000000000001"} {
		if _, _, e := Recipient(s); e == nil {
			t.Fatal("accepted invalid", s)
		}
	}
}
