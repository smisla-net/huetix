//go:build linux

// Command huetix-update-check verifies offline notices or follows an opt-in HTTPS feed.
// It never pulls images, applies software or initializes local trust.
package main

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/releaseinfo/localread"
)

func main() { os.Exit(run(os.Args)) }
func run(args []string) int {
	if len(args) == 6 && (args[1] == "sync" || args[1] == "watch") {
		return syncChannel(args)
	}
	if len(args) == 6 && args[1] == "next-profile" {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		b, ok := localread.NextProfile(ctx, args[2], args[3], args[4], args[5])
		if !ok {
			return 1
		}
		if _, err := os.Stdout.Write(b); err != nil {
			return 1
		}
		return 0
	}
	if len(args) != 5 || (args[1] != "record" && args[1] != "offer" && args[1] != "offline") {
		os.Stderr.WriteString("usage: huetix-update-check record|offer|offline /absolute/profile-dir /absolute/inbox-dir INDEPENDENT_PROFILE_SHA256\n       huetix-update-check sync|watch /absolute/profile-dir /absolute/inbox-dir INDEPENDENT_PROFILE_SHA256 https://HOST/PATH/stable.json\n       huetix-update-check next-profile /absolute/profile-dir /absolute/inbox-dir INDEPENDENT_PROFILE_SHA256 IMAGE_AT_DIGEST\n")
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if args[1] == "offline" {
		if localread.Offline(ctx, args[2], args[3], args[4]) {
			return 0
		}
		return 1
	}
	if args[1] == "offer" {
		v, ok := localread.ReadOffer(ctx, args[2], args[3], args[4])
		if !ok || json.NewEncoder(os.Stdout).Encode(v) != nil {
			return 1
		}
		return 0
	}
	v := localread.Record(ctx, args[2], args[3], args[4])
	if json.NewEncoder(os.Stdout).Encode(v) != nil {
		return 1
	}
	if usable(v.State) {
		return 0
	}
	return 1
}
