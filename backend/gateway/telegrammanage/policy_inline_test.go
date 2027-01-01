package telegrammanage

import "testing"

func TestPrivateInlineSearchIsReadOnly(t *testing.T) {
	r, c := fixture()
	r.Context = PrivateInlineSearch
	c.Grant.Permissions = knownPermissions
	for _, a := range []Action{OrdersRead, MetricsRead, InvoiceCreate} {
		r.Action = a
		if Allows(r, c) != (a == OrdersRead) {
			t.Fatalf("incorrect inline authorization for %q", a)
		}
	}
	r.Action = OrdersRead
	c.Contact.Confirmed = false
	if Allows(r, c) {
		t.Fatal("no private contact")
	}
}
