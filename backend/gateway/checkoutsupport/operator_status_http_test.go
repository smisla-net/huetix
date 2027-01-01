package checkoutsupport

import (
	"context"
	"net/http"
	"testing"
)

func TestOperatorSupportStatusSeparatesOffDeniedAndUnavailable(t *testing.T) {
	a, b, _, _ := supportTest(t)
	var reads int
	var revoke, down, authDown bool
	cfg := OperatorInboxHTTPConfig{
		Origin: inboxTestOrigin,
		Authorize: func(r *http.Request, p string) error {
			if authDown {
				return ErrUnavailable
			}
			if revoke || fixtureInboxAuth(r, p) != nil {
				return ErrAccess
			}
			return nil
		},
	}
	profile := func(ctx context.Context, project string) (bool, error) {
		if ctx.Err() != nil || (project != a.Project() && project != b.Project()) {
			t.Fatal("policy read did not preserve scoped project")
		}
		reads++
		if down {
			return false, ErrUnavailable
		}
		return project == a.Project(), nil
	}
	mk := func(p func(context.Context, string) (bool, error)) http.Handler {
		t.Helper()
		h, err := NewOperatorStatusHTTP(cfg, p)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	path := func(s Scope) string { return operatorInboxPrefix + s.Project() + operatorStatusPath }
	check := func(h http.Handler, want int, mode string, s Scope, owner string, edit func(*http.Request)) {
		t.Helper()
		w := inboxCall(t, h, "GET", path(s), owner, "", edit)
		raw := ""
		if want == http.StatusOK {
			raw = "{\"checkout_web\":\"" + mode + "\",\"telegram_relay\":\"not_connected\"}\n"
		}
		if w.Code != want || w.Body.String() != raw || w.Header().Get("Access-Control-Expose-Headers") != "" {
			t.Fatal("status differed from qualified scope/profile", w.Code)
		}
	}
	off, selected := mk(nil), mk(profile)
	check(off, 200, "installation_off", a, a.Project(), nil)
	check(selected, 404, "", b, a.Project(), nil)
	check(selected, 404, "", a, "", nil)
	check(selected, 404, "", a, a.Project(), func(r *http.Request) { r.Header.Del("X-Huetix-CSRF") })
	check(selected, 404, "", a, a.Project(), func(r *http.Request) { r.Header.Set("Origin", "https://outside.example.org") })
	if reads != 0 {
		t.Fatal("OFF or refused status reached the support pool")
	}
	check(selected, 200, "enabled", a, a.Project(), nil)
	check(selected, 200, "project_off", b, b.Project(), nil)
	down = true
	check(selected, 503, "", a, a.Project(), nil)
	down = false
	lostSession := mk(func(ctx context.Context, project string) (bool, error) {
		v, err := profile(ctx, project)
		revoke = true
		return v, err
	})
	check(lostSession, 404, "", a, a.Project(), nil)
	revoke, authDown = false, true
	check(selected, 503, "", a, a.Project(), nil)
	if reads != 4 {
		t.Fatal("authorization/unavailability paths read an unexpected scope", reads)
	}
}
