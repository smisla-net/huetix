package paymentcontract

import "testing"

func TestReservedLocalCallback(t *testing.T) {
	const project = "prj_abcd"
	const origin = "https://checkout.example.org"
	if LocalCallbackPath(project) != "/api/portal/demo-local/prj_abcd" {
		t.Fatal("new callback path")
	}
	for _, prefix := range []string{"/api/portal/demo-local/", "/api/coss/demo-local/"} {
		if !ReservedLocalCallback(origin+prefix+project, project) {
			t.Fatalf("missed reserved path %q", prefix)
		}
		for _, wrong := range []string{"", "prj_def", project + "/tail", project + "?key=value"} {
			if ReservedLocalCallback(origin+prefix+wrong, project) {
				t.Fatalf("unexpected match %q", wrong)
			}
		}
	}
	if ReservedLocalCallback(origin+"/api/portal/demo-local/", "") || ReservedLocalCallback(origin+"/webhook/"+project, project) {
		t.Fatal("invalid destination admitted")
	}
}
