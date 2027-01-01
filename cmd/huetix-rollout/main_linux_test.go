//go:build linux

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/maintenance"
	"github.com/smisla-net/huetix/backend/gateway/releaseinfo/localread"
)

func TestApprovedTarget(t *testing.T) {
	const path = "registry.example.org/team/huetix"
	suffix := "@sha256:" + strings.Repeat("a", 64)
	if !approvedTarget(path, path, path+suffix) {
		t.Fatal("matching operator, profile and image pins rejected")
	}
	for _, tc := range []struct{ operator, profile, image string }{
		{"", path, path + suffix},
		{path, path + "-other", path + suffix},
		{path, path, path + "-other" + suffix},
		{path, path, path + ":latest"},
		{path, path, path + "@sha256:" + strings.Repeat("0", 64)},
		{path, path, path + suffix + "\n"},
		{path, path, path + suffix[:len(suffix)-1]},
	} {
		if approvedTarget(tc.operator, tc.profile, tc.image) {
			t.Errorf("accepted inconsistent pins %+v", tc)
		}
	}
	for _, invalid := range []string{"", "local", "https://" + path, path + ":tag", path + "/../name", path + suffix, path + strings.Repeat("a", 128)} {
		if approvedTarget(invalid, invalid, invalid+suffix) {
			t.Errorf("accepted invalid repository %q", invalid)
		}
	}
}

func TestCommissionedService(t *testing.T) {
	const repo = "registry.example.org/team/huetix@sha256:"
	src, dst := strings.Repeat("a", 40), strings.Repeat("b", 40)
	original, target := repo+strings.Repeat("c", 64), repo+strings.Repeat("d", 64)
	template, e := os.ReadFile("../../deploy/compose.yaml")
	if e != nil {
		t.Fatal(e)
	}
	raw := strings.NewReplacer("$"+"{HUETIX_IMAGE:?}", original, "$"+"{HUETIX_BUILD:?}", src).Replace(string(template))
	raw = strings.Replace(raw, "      - installation:/run/huetix-install:ro\n      - mode:/run/huetix-mode:ro\n      - networks:/run/huetix-networks:ro\n      - maintenance", "      - installation:/run/huetix-install:ro\n      - mode:/run/huetix-mode:ro\n      - networks:/run/huetix-networks:ro\n      - /srv/approval:/run/huetix-approval:ro\n      - maintenance", 1)
	prefix, gate, ok := strings.Cut(raw, "\n  gateway:\n")
	if !ok {
		t.Fatal("missing gateway")
	}
	updated := prefix + "\n  gateway:\n" + strings.NewReplacer(original, target, src, dst).Replace(gate)
	j := maintenance.Schedule{Source: src, Target: maintenance.Target{Version: "1.2.3", Image: target, Build: dst, Expires: time.Now().Unix() + 120}}
	for _, tc := range []struct{ name, want, calls string }{
		{"normal", "sent", "GET PATCH GET POST "}, {"stale", "blocked", "GET "}, {"changed", "unknown", "GET PATCH GET "}, {"expired", "blocked", "GET "}, {"wrong-pin", "blocked", ""}, {"refused", "unknown", "GET PATCH GET POST "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := raw
			if tc.name == "stale" {
				current += "\n"
			}
			calls := ""
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("auth")
				}
				calls += r.Method + " "
				if r.URL.Path != "/api/v1/services/demo" && r.Method != "POST" {
					t.Error("wrong path")
				}
				switch r.Method {
				case "GET":
					json.NewEncoder(w).Encode(map[string]string{"uuid": "demo", "docker_compose_raw": current})
				case "PATCH":
					var p map[string]string
					if json.NewDecoder(r.Body).Decode(&p) != nil || len(p) != 1 {
						t.Error("patch fields")
					}
					raw, e := base64.StdEncoding.DecodeString(p["docker_compose_raw"])
					if e != nil || string(raw) != updated {
						t.Error("unexpected changes")
					}
					if tc.name != "changed" {
						current = string(raw)
					}
					w.WriteHeader(200)
				case "POST":
					if r.URL.RequestURI() != "/api/v1/services/demo/restart?latest=true" || current != updated {
						t.Error("unsafe restart")
					}
					if tc.name == "refused" {
						w.WriteHeader(409)
					} else {
						w.WriteHeader(202)
					}
				default:
					t.Error("verb")
				}
			}))
			defer srv.Close()
			r := runner{endpoint: srv.URL + "/api/v1/services/demo", client: srv.Client(), id: "demo", token: "fixture", dir: t.TempDir(), current: []byte(raw), anchor: strings.Repeat("1", 64) + " 123 " + src, source: src, image: original, pin: target, read: func(context.Context) (localread.Offer, bool) {
				return localread.Offer{Image: target, Build: dst, Version: j.Target.Version, Expires: j.Target.Expires}, tc.name != "expired"
			}}
			if tc.name == "wrong-pin" {
				r.pin = original
			}
			if got := r.execute(context.Background(), j); got != tc.want || calls != tc.calls {
				t.Fatalf("%s %s", got, calls)
			}
			if tc.want == "sent" {
				b, e := os.ReadFile(filepath.Join(r.dir, dst))
				if e != nil || string(b) != r.anchor+" "+dst+"\n" {
					t.Error("missing receipt")
				}
			}
		})
	}
}
