package cmd

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"testing/fstest"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/telegramruntime"
	"github.com/smisla-net/huetix/backend/gateway/telegramruntimeconfig"
)

func TestGatewayTelegramDisabledDoesNotReadOptionalPaths(t *testing.T) {
	for _, flag := range []string{"", "0"} {
		got, err := gatewayTelegramConfig(func(k string) string {
			if k != "HUETIX_M0_PROJECT_TELEGRAM" {
				t.Fatalf("disabled optional config read %s", k)
			}
			return flag
		})
		if err != nil || got.Enabled {
			t.Fatalf("disabled rejected: %v", err)
		}
	}
}

func TestGatewayTelegramGenerationIsCanonical(t *testing.T) {
	vals := map[string]string{"HUETIX_M0_PROJECT_TELEGRAM": "1", "HUETIX_M0_PROJECT_TELEGRAM_VAULT_FILE": "/fake/vault", "HUETIX_M0_PROJECT_TELEGRAM_SHARED_TOKEN_FILE": "/fake/shared"}
	for _, gen := range []string{"0", "01", "+1", "-1", " 1", "9223372036854775808"} {
		vals["HUETIX_M0_PROJECT_TELEGRAM_SHARED_GENERATION"] = gen
		got, err := gatewayTelegramConfig(func(k string) string { return vals[k] })
		if err == nil || got.Enabled {
			t.Fatalf("invalid generation %q enabled", gen)
		}
	}
	vals["HUETIX_M0_PROJECT_TELEGRAM_SHARED_GENERATION"] = "7"
	got, err := gatewayTelegramConfig(func(k string) string { return vals[k] })
	if err != nil || !got.Enabled || got.SharedBotGeneration != 7 || got.VaultKeyPath != "/fake/vault" || got.SharedBotTokenPath != "/fake/shared" {
		t.Fatalf("canonical optional config failed: %v", err)
	}
}

func TestProjectTelegramOptionalStartupState(t *testing.T) {
	ok := &telegramruntime.Runtime{API: &owner.TelegramProjectAPI{}}
	for _, tc := range []struct {
		flag    string
		open    *telegramruntime.Runtime
		want    owner.TelegramSettingsState
		opening int
	}{
		{"", nil, owner.TelegramSettingsDisabled, 0},
		{"0", nil, owner.TelegramSettingsDisabled, 0},
		{"not-a-valid-flag", nil, owner.TelegramSettingsUnavailable, 0},
		{"1", nil, owner.TelegramSettingsUnavailable, 1},
		{"1", ok, "", 1},
	} {
		var calls int
		runtime, state := selectGatewayTelegram(func(k string) string {
			if k == "HUETIX_M0_PROJECT_TELEGRAM" {
				return tc.flag
			}
			if tc.flag != "1" {
				t.Fatal("disabled or invalid selection inspected optional fields")
			}
			return ""
		}, func(cfg telegramruntimeconfig.Config) (*telegramruntime.Runtime, error) {
			calls++
			if tc.open == nil {
				return nil, telegramruntime.ErrUnavailable
			}
			return tc.open, nil
		})
		if state != tc.want || runtime != tc.open || calls != tc.opening {
			t.Fatal("optional-state classification changed admission")
		}
	}
}

func TestGatewayTelegramProjectAccessReadSelection(t *testing.T) {
	legacy := gateway.FixedFiatRuntimeState{}
	manualRUB := gateway.FixedFiatRuntimeState{Profile: gateway.FixedFiatRuntimeManual}
	installedOff := gateway.FixedFiatRuntimeState{Profile: gateway.FixedFiatRuntimeManualCommon}
	installedOn := gateway.FixedFiatRuntimeState{Profile: gateway.FixedFiatRuntimeManualCommon, WriterCapability: true}
	for _, tc := range []struct {
		name     string
		flag     string
		state    gateway.FixedFiatRuntimeState
		admitErr error
		wantBind bool
		wantErr  bool
	}{
		{name: "default off", state: installedOff},
		{name: "explicit off", flag: "0", state: installedOff},
		{name: "invalid", flag: " 1", state: installedOff, wantErr: true},
		{name: "legacy refused", flag: "1", state: legacy, wantErr: true},
		{name: "manual-rub refused", flag: "1", state: manualRUB, wantErr: true},
		{name: "installed write capability refused", flag: "1", state: installedOn, wantErr: true},
		{name: "installed off admitted", flag: "1", state: installedOff, wantBind: true},
		{name: "separate qualification failed", flag: "1", state: installedOff,
			admitErr: errors.New("synthetic catalog detail"), wantBind: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			cfg := gateway.HTTPConfig{OwnerOrigin: "https://owner.example.org", CheckoutOrigin: "https://pay.example.org",
				TelegramSettingsState: owner.TelegramSettingsDisabled}
			bound := cfg
			bound.OwnerAssets = fstest.MapFS{}
			calls := 0
			got, err := selectGatewayTelegramProjectAccessRead(ctx, tc.flag, tc.state, cfg,
				func(received context.Context, input gateway.HTTPConfig) (gateway.HTTPConfig, error) {
					calls++
					if received != ctx || !reflect.DeepEqual(input, cfg) {
						t.Fatal("qualification received a different context or HTTP configuration")
					}
					return bound, tc.admitErr
				})
			if calls > 1 || (calls == 1) != tc.wantBind {
				t.Fatalf("qualification calls = %d, expected selection %t", calls, tc.wantBind)
			}
			var wantErr error
			if tc.wantErr {
				wantErr = errGatewayTelegramProjectAccessRead
			}
			if err != wantErr {
				t.Fatal("selection returned an unexpected diagnostic")
			}
			want := cfg
			if tc.wantBind && !tc.wantErr {
				want = bound
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatal("selection lost part of the HTTP configuration")
			}
		})
	}
}
