package cmd

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"os"
	"strconv"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/telegramruntime"
	"github.com/smisla-net/huetix/backend/gateway/telegramruntimeconfig"
)

const gatewayTelegramProjectAccessReadEnv = "HUETIX_M0_TELEGRAM_PROJECT_ACCESS_READ"

var errGatewayTelegramProjectAccessRead = errors.New("optional Telegram project access read unavailable")

// The optional owner list uses the separately admitted issuance disabled catalog and
// grant-list projection. Telegram notification settings and token files are
// independent of this selection.
func selectGatewayTelegramProjectAccessRead(ctx context.Context, setting string, state gateway.FixedFiatRuntimeState,
	cfg gateway.HTTPConfig, bind func(context.Context, gateway.HTTPConfig) (gateway.HTTPConfig, error),
) (gateway.HTTPConfig, error) {
	switch setting {
	case "", "0":
		return cfg, nil
	case "1":
		if state == (gateway.FixedFiatRuntimeState{Profile: gateway.FixedFiatRuntimeManualCommon}) {
			selected, err := bind(ctx, cfg)
			if err == nil {
				return selected, nil
			}
		}
	}
	return cfg, errGatewayTelegramProjectAccessRead
}

const gatewayTelegramProjectAccessWriteEnv = "HUETIX_M0_TELEGRAM_PROJECT_ACCESS_WRITE"

var errGatewayTelegramProjectAccessWrite = errors.New("optional Telegram project access write unavailable")

func selectGatewayTelegramProjectAccessWrite(ctx context.Context, read, write string, state gateway.FixedFiatRuntimeState,
	cfg gateway.HTTPConfig, bind func(context.Context, gateway.HTTPConfig) (gateway.HTTPConfig, error),
) (gateway.HTTPConfig, error) {
	switch write {
	case "", "0":
		return cfg, nil
	case "1":
		if read == "1" && state == (gateway.FixedFiatRuntimeState{Profile: gateway.FixedFiatRuntimeManualCommon}) {
			selected, err := bind(ctx, cfg)
			if err == nil {
				return selected, nil
			}
		}
	}
	return cfg, errGatewayTelegramProjectAccessWrite
}

func gatewayTelegramConfig(get func(string) string) (telegramruntimeconfig.Config, error) {
	flag := get("HUETIX_M0_PROJECT_TELEGRAM")
	if flag == "" || flag == "0" {
		return telegramruntimeconfig.Config{}, nil
	}
	if flag != "1" {
		return telegramruntimeconfig.Config{}, telegramruntime.ErrUnavailable
	}
	cfg := telegramruntimeconfig.Config{Enabled: true, VaultKeyPath: get("HUETIX_M0_PROJECT_TELEGRAM_VAULT_FILE"),
		SharedBotTokenPath: get("HUETIX_M0_PROJECT_TELEGRAM_SHARED_TOKEN_FILE")}
	if v := get("HUETIX_M0_PROJECT_TELEGRAM_SHARED_GENERATION"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 || strconv.FormatInt(n, 10) != v {
			return telegramruntimeconfig.Config{}, telegramruntime.ErrUnavailable
		}
		cfg.SharedBotGeneration = n
	}
	return cfg, nil
}

// selectGatewayTelegram preserves the public difference between an operator
// leaving the feature off and a failed optional startup, without retaining a
// configuration error, secret, or chat identity in the HTTP configuration.
func selectGatewayTelegram(get func(string) string, open func(telegramruntimeconfig.Config) (*telegramruntime.Runtime, error)) (*telegramruntime.Runtime, owner.TelegramSettingsState) {
	cfg, err := gatewayTelegramConfig(get)
	if err != nil {
		return nil, owner.TelegramSettingsUnavailable
	}
	if !cfg.Enabled {
		return nil, owner.TelegramSettingsDisabled
	}
	rt, err := open(cfg)
	if err != nil || rt == nil || rt.API == nil {
		return nil, owner.TelegramSettingsUnavailable
	}
	return rt, ""
}

func configureGatewayTelegram(ctx context.Context, db *sql.DB, username string) (*telegramruntime.Runtime, owner.TelegramSettingsState) {
	rt, state := selectGatewayTelegram(os.Getenv, func(cfg telegramruntimeconfig.Config) (*telegramruntime.Runtime, error) {
		return telegramruntime.Open(ctx, db, username, cfg)
	})
	if state == owner.TelegramSettingsUnavailable {
		log.Print("optional project Telegram unavailable")
	}
	return rt, state
}
