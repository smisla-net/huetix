package owner

import (
	"bytes"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/audience"
	"golang.org/x/crypto/bcrypt"
)

func TestCheckoutAudiencePolicyChangesDuringOwnerRead(t *testing.T) {
	const actor, password = "fixture-owner", "synthetic-test-password"
	const a, b = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	week := now.AddDate(0, 0, -7-(int(now.Weekday())+6)%7).Format(time.DateOnly)
	// Only a synthetic, already closed aggregate. No publisher or buyer events.
	publish := func() {
		t.Helper()
		if err := audience.Run([]string{"device", dir, a}, nil, io.Discard); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, a+".audience.json")
		raw, err := os.ReadFile(file)
		if err != nil || !bytes.HasSuffix(raw, []byte(`"Weeks":{}}`)) {
			t.Fatal("missing private operator state")
		}
		weeks := `"Weeks":{"` + week + `":{"Countries":{},"Devices":{"desktop":12}}}`
		if err := os.WriteFile(file, bytes.Replace(raw, []byte(`"Weeks":{}`), []byte(weeks), 1), 0600); err != nil {
			t.Fatal(err)
		}
	}
	off := func() {
		t.Helper()
		// Fail instead of hanging if a reader ever spans the DB query.
		fd, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		locked := syscall.Flock(int(fd.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err := fd.Close(); locked != nil || err != nil {
			t.Fatal("operator blocked by an in-flight owner lookup")
		}
		if err := audience.Run([]string{"off", dir, a}, nil, io.Discard); err != nil {
			t.Fatal(err)
		}
	}

	// Reuse the stock ownership SELECT fixture. Its second call is after
	// the first audience snapshot, before the final session check.
	var project string
	var lookups int
	var afterRead func()
	db := sql.OpenDB(&ownerFiatCreateConnector{query: func(tx bool, args []driver.NamedValue) {
		if tx || len(args) != 2 || args[0].Value != project || args[1].Value != actor {
			t.Fatal("wrong project or owner")
		}
		lookups++
		if lookups == 2 && afterRead != nil {
			afterRead()
		}
	}})
	defer db.Close()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	service, err := New(db, Config{Origin: testOrigin, Username: actor, PasswordHash: string(hash)})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	service.Mount(router)
	service.MountCheckoutAudience(router, dir)
	browser := ownerTestBrowser{t: t, router: router}
	login := browser.call("POST", "/api/auth/login", gin.H{"username": actor, "password": password}, testOrigin, 200)
	browser.csrf = login.Data["csrf_token"].(string)
	get := func(id string, change func(), status int, want map[string]any) {
		t.Helper()
		project, lookups, afterRead = id, 0, change
		r := browser.request(http.MethodGet, "/api/admin/projects/"+id+"/checkout-analytics/audience?week="+week, nil, testOrigin)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if lookups != 2 || w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("lookups=%d status=%d, want two lookups and %d with no-store", lookups, w.Code, status)
		}
		var got map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		scope := w.Header().Get(checkoutAnalyticsProjectHeader)
		if want != nil {
			if scope != id || !reflect.DeepEqual(got, map[string]any{"code": float64(status), "data": want}) {
				t.Fatal("wrong project, aggregate or wire fields")
			}
			return
		}
		code := "owner_unavailable"
		if status == http.StatusForbidden {
			code = "auth.session_expired"
		}
		if scope != "" || !reflect.DeepEqual(got, map[string]any{"code": float64(status), "error": map[string]any{"code": code}}) {
			t.Fatal("refusal disclosed an old report or changed the error contract")
		}
	}
	available := map[string]any{
		"week": week, "mode": "device", "state": "available",
		"countries": map[string]any{}, "devices": map[string]any{"desktop": float64(12)},
	}
	disabled := map[string]any{"week": week, "mode": "off", "state": "off", "countries": nil, "devices": nil}
	publish()
	get(a, nil, 200, available)
	get(a, off, 503, nil)
	get(a, nil, 200, disabled)
	publish()
	get(a, func() {
		off()
		publish() // Same mode and totals, new revision.
	}, 503, nil)
	get(a, nil, 200, available)
	get(b, nil, 200, disabled)
	get(a, func() { service.sessions.Revoke(browser.cookie.Value) }, 403, nil)
}
