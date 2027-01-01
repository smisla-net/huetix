package owner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/authsession"
	"github.com/smisla-net/huetix/backend/gateway/maintenance"
)

func TestWorkspaceMaintenanceOwnerAndSignedSchedule(t *testing.T) {
	fixture := updateFixture(t)
	fixture.now = time.Now().UTC().Truncate(time.Second)
	fixture.current.PublishedAt = fixture.now.Unix() - 20
	fixture.current.ExpiresAt = fixture.now.Unix() + 60
	auth := &Service{config: Config{Origin: updateTestOrigin, Username: "owner"}, host: "owner-update.example.test", sessions: authsession.New()}
	token, err := auth.sessions.Mint("owner")
	if err != nil {
		t.Fatal(err)
	}
	store := maintenance.Store{Dir: t.TempDir()}
	router := gin.New()
	now := fixture.now.Unix()
	ev := fixture.evidence(t, fixture.candidate, fixture.current, fixture.current)
	source := fixture.installed.Image.BuildID
	selected := &UpdateStatusSelection{Policy: fixture.policy, Installed: fixture.installed, Readback: func(_ context.Context, accept func(UpdateStatusEvidence)) bool { accept(ev); return true }}
	auth.mountMaintenance(router.Group("/api/admin/workspace", noStore, auth.RequireOwner, noQuery), store, selected, source, func() time.Time { return time.Unix(now, 0) })
	call := func(body string, csrf bool, status int) maintenance.View {
		t.Helper()
		method := "POST"
		if body == "" {
			method = "GET"
		}
		req := httptest.NewRequest(method, updateTestOrigin+"/api/admin/workspace/maintenance", bytes.NewBufferString(body))
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		if csrf {
			req.Header.Set("X-Huetix-CSRF", auth.csrf(token))
		}
		if body != "" {
			req.Header.Set("Origin", updateTestOrigin)
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("got %d instead of %d: %s", rec.Code, status, rec.Body.String())
		}
		var v struct {
			Data maintenance.View `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v.Data
	}
	const backup = `{"action":"backup"}`
	call(backup, false, 403)
	v := call(backup, true, 200)
	if v.Status != "running" || len(v.Backup) != 32 {
		t.Fatal("expected request")
	}
	call(backup, true, 409)
	if err := os.WriteFile(filepath.Join(store.Dir, "backup.result"), []byte(fmt.Sprintf("%s ok %d %s\n", v.Backup, now, source)), 0644); err != nil {
		t.Fatal(err)
	}
	if err := store.Heartbeat(now); err != nil {
		t.Fatal(err)
	}
	image := fixture.policy.Repository + "@" + fixture.current.Release.Image.ManifestDigest
	plan := func(prev, img string, at int64) string {
		return fmt.Sprintf(`{"action":"schedule","schedule":"%s","backup":"%s","version":"%s","image":"%s","at":%d,"verified":true}`, prev, v.Backup, fixture.current.Release.Version, img, at)
	}
	install := func(prev string) string {
		return strings.Replace(plan(prev, image, 0), `"action":"schedule"`, `"action":"install"`, 1)
	}
	call(install(""), false, 403)
	call(strings.Replace(install(""), `"verified":true`, `"verified":false`, 1), true, 400)
	call(strings.Replace(install(""), `"at":0`, `"at":1`, 1), true, 400)
	call(strings.Replace(install(""), image, image+"x", 1), true, 409)
	call(strings.Replace(install(""), v.Backup, "stale", 1), true, 409)
	call(plan("", image+"x", now+20), true, 409)
	call(plan("", image, now+60), true, 409)
	j := call(plan("", image, now+20), true, 200).Schedule
	if j == nil || j.Target.Build != fixture.current.Release.Image.BuildID {
		t.Fatal("missing target")
	}
	call(plan("", image, now+25), true, 409)
	call(install(j.ID), true, 409)
	call(`{"action":"cancel","schedule":"`+j.ID+`"}`, true, 200)
	previous := j.ID
	j = call(install(previous), true, 200).Schedule
	if j == nil || j.At != now+1 || j.Target.Build != fixture.current.Release.Image.BuildID || j.Backup != v.Backup {
		t.Fatal("immediate install lost the approved target or backup")
	}
	call(install(previous), true, 409)
	if j == nil || j.State != "scheduled" {
		t.Fatal("not scheduled")
	}
	now += 31
	admit := func(job maintenance.Schedule) bool { return job.ID == j.ID }
	claimed, e := store.Claim(now, source, admit)
	if e != nil || claimed == nil {
		t.Fatal("claim", e)
	}
	if again, e := store.Claim(now, source, admit); e != nil || again != nil {
		t.Fatal("duplicate dispatch", e)
	}
	call(`{"action":"cancel","schedule":"`+j.ID+`"}`, true, 409)
	if stuck, err := store.View(now + 301); err != nil || stuck.Schedule.State != "unknown" || store.StartBackup(stuck, v.Backup, source) == nil {
		t.Fatal("lost recovery point")
	}
	if e = store.Finish(j.ID, "sent"); e != nil {
		t.Fatal(e)
	}
	call(plan(j.ID, image, now+5), true, 409)
	call(`{"action":"backup","backup":"`+v.Backup+`"}`, true, 409)
	call(`{"action":"reconcile","verified":true,"schedule":"`+j.ID+`"}`, true, 200)
	reviewed := call("", true, 200)
	if store.Plan(reviewed, j.ID, v.Backup, fixture.current.Release.Image.BuildID, j.Target, now, now+5) == nil {
		t.Fatal("accepted backup on another build")
	}
	j = call(plan(j.ID, image, now+5), true, 200).Schedule
	if other, e := store.Claim(now+6, source, func(maintenance.Schedule) bool { return false }); e != nil || other != nil {
		t.Fatal("changed offer dispatched", e)
	}
	if view := call("", true, 200); view.Schedule == nil || view.Schedule.State != "blocked" {
		t.Fatal("missing blocked state")
	}
}
