package gateway

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRPCConfigLegacyAndIndependentReserve(t *testing.T) {
	const primary = "https://primary.invalid/provider-primary-secret"
	const reserve = "https://reserve.invalid/provider-reserve-secret"
	dir := t.TempDir()
	file := func(name, value string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	p := file("primary-file-secret", primary+"\r\n")
	sameEndpoint := file("duplicate-file-secret", "https://PRIMARY.invalid:443/provider-primary-secret")
	r := file("reserve-file-secret", "\n"+reserve+"\n")
	blank := file("blank-file-secret", " \r\n")
	tooLong := file("long-file-secret", strings.Repeat("x", maxRPCFileSize+1))
	absent := filepath.Join(dir, "missing-file-secret")
	for _, tc := range []struct {
		name, inline, primary, reserve, wantPrimary, wantReserve string
		primaryBad, reserveBad                                   bool
	}{
		{name: "unconfigured"},
		{name: "legacy inline", inline: " " + primary + " ", wantPrimary: primary},
		{name: "legacy file", primary: p, wantPrimary: primary},
		{name: "two files", primary: p, reserve: r, wantPrimary: primary, wantReserve: reserve},
		{name: "legacy inline plus reserve file", inline: primary, reserve: r, wantPrimary: primary, wantReserve: reserve},
		{name: "legacy primary conflict", inline: primary, primary: p, reserve: r, primaryBad: true, reserveBad: true},
		{name: "reserve without primary", reserve: r, reserveBad: true},
		{name: "duplicate reserve", inline: primary, reserve: p, wantPrimary: primary, reserveBad: true},
		{name: "normalized duplicate reserve", inline: primary, reserve: sameEndpoint, wantPrimary: primary, reserveBad: true},
		{name: "missing primary keeps reserve inactive", primary: absent, reserve: r, primaryBad: true, reserveBad: true},
		{name: "absent reserve preserves primary", primary: p, reserve: absent, wantPrimary: primary, reserveBad: true},
		{name: "blank reserve preserves primary", primary: p, reserve: blank, wantPrimary: primary, reserveBad: true},
		{name: "too large reserve preserves primary", primary: p, reserve: tooLong, wantPrimary: primary, reserveBad: true},
		{name: "directory is not a reserve file", primary: p, reserve: dir, wantPrimary: primary, reserveBad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, readErr := ReadRPCConfig(tc.inline, tc.primary, tc.reserve)
			if cfg.primary != tc.wantPrimary || cfg.reserve != tc.wantReserve || cfg.primaryInvalid != tc.primaryBad ||
				cfg.reserveInvalid != tc.reserveBad || (readErr != nil) != (tc.primaryBad || tc.reserveBad) {
				t.Fatal("source config did not preserve the intended lanes")
			}
			wire, err := json.Marshal(cfg)
			if err != nil || string(wire) != "{}" {
				t.Fatal("source credentials are JSON-visible")
			}
			all := fmt.Sprintf("%+v %#v %v", cfg, cfg, readErr)
			if strings.Contains(all, "secret") || strings.Contains(all, "https://") {
				t.Fatal("source credentials are diagnostic-visible")
			}
		})
	}
}

func TestRPCConfigHistoryAgeBoundToItsLane(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "reserve")
	if err := os.WriteFile(path, []byte("https://reserve.invalid/hidden"), 0600); err != nil {
		t.Fatal(err)
	}
	const primary = "https://primary.invalid/hidden"
	for _, tc := range []struct {
		name, primary, reserve, pAge, rAge string
		wantP, wantR                       time.Duration
		pBad, rBad                         bool
	}{
		{name: "legacy", primary: primary, reserve: path},
		{name: "primary only", primary: primary, pAge: "63m"},
		{name: "independent ages", primary: primary, reserve: path, pAge: "2h", rAge: "48h", wantP: 2 * time.Hour, wantR: 48 * time.Hour},
		{name: "bad primary also prevents reserve promotion", primary: primary, reserve: path, pAge: "hidden", pBad: true, rBad: true},
		{name: "invalid reserve disables only itself", primary: primary, reserve: path, pAge: "2h", rAge: "10ms", wantP: 2 * time.Hour, rBad: true},
		{name: "reserve age without lane", primary: primary, rAge: "2h", rBad: true},
		{name: "zero isn't unset", primary: primary, pAge: "0s", pBad: true},
		{name: "negative limit", primary: primary, pAge: "-1s", pBad: true},
		{name: "age needs endpoint", pAge: "1s", pBad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantP := tc.wantP
			if tc.name == "primary only" {
				wantP = 63 * time.Minute
			}
			cfg, err := ReadRPCConfigWithHistory(tc.primary, "", tc.reserve, tc.pAge, tc.rAge)
			if (err != nil) != (tc.pBad || tc.rBad) || cfg.primaryInvalid != tc.pBad || cfg.reserveInvalid != tc.rBad || cfg.primaryHistoryMaxAge != wantP || cfg.reserveHistoryMaxAge != tc.wantR ||
				(cfg.primary != "") != (tc.primary != "" && !tc.pBad) || (cfg.reserve != "") != (tc.reserve != "" && !tc.rBad) ||
				strings.Contains(fmt.Sprintf("%v", err), "hidden") {
				t.Fatal("unexpected history admission configuration")
			}
		})
	}
}
