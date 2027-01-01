package telegramruntime

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/owner"
	"github.com/smisla-net/huetix/backend/gateway/telegramdelivery"
	"github.com/smisla-net/huetix/backend/gateway/telegramruntimeconfig"
	"github.com/smisla-net/huetix/backend/gateway/telegramsettings"
	"github.com/smisla-net/huetix/backend/gateway/telegramteststore"
)

var ErrUnavailable = errors.New("optional project Telegram unavailable")

type Runtime struct {
	API     *owner.TelegramProjectAPI
	worker  telegramdelivery.Worker
	db      *sql.DB
	owner   string
	support *supportAlerts
}

// Open is a read-only opt-in. Only the separate operator command may prepare
// the schema, and only explicit capture installation may attach source hooks.
func Open(ctx context.Context, db *sql.DB, username string, cfg telegramruntimeconfig.Config) (*Runtime, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if db == nil || username == "" {
		return nil, ErrUnavailable
	}
	limited, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var installed bool
	err := db.QueryRowContext(limited, `
  SELECT COALESCE(bool_and(COALESCE(has_table_privilege(to_regclass('huetix_notify.'||n),'SELECT'),false)),false)
  FROM unnest(ARRAY['project_settings','project_bot_secret','project_intents','project_bindings',
      'telegram_bot_gate','project_delivery','test_challenges','test_bot_admission']) AS t(n)
 `).Scan(&installed)
	if err != nil || !installed {
		return nil, ErrUnavailable
	}
	c, err := telegramruntimeconfig.Load(cfg)
	if err != nil {
		return nil, ErrUnavailable
	}
	api, err := owner.NewTelegramSettingsBackend(db, owner.TelegramSettingsStore{LoadOwned: telegramsettings.LoadOwned, SaveOwned: telegramsettings.SaveOwned}, username, c.SharedBot, c.Vault)
	if err != nil {
		return nil, ErrUnavailable
	}
	tr := telegramdelivery.NewTransport()
	verify, err := owner.NewTelegramVerificationPG(db, username, c.SharedBot, c.SharedToken, c.Vault, tr, telegramteststore.CheckPending)
	if err != nil {
		return nil, ErrUnavailable
	}
	api.Verification = verify
	api.DeliveryRead = owner.NewTelegramProjectDeliveryReadPG(db)
	return &Runtime{API: api, db: db, owner: username, worker: telegramdelivery.Worker{Store: telegramdelivery.PGStore{DB: db}, Resolve: NewResolver(db, c.Vault, c.SharedBot, c.SharedToken), Transport: tr}}, nil
}

// Run is independent of payment, merchant callbacks and readiness. Both idle
// work and database/provider errors are bounded; stopping the gateway never
// creates a retry permission for an in-flight Telegram message.
func (r *Runtime) Run(ctx context.Context, report func()) {
	if r == nil {
		return
	}
	if r.support != nil {
		done := make(chan struct{})
		go func() { defer close(done); r.support.run(ctx, report) }()
		defer func() { <-done }()
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var latest time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		// If a tick and shutdown are both ready, select may choose the tick.
		// Once also checks the shared context immediately before claiming.
		if ctx.Err() != nil {
			return
		}
		bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
		_, err := r.worker.Once(bounded)
		cancel()
		if err != nil && report != nil && ctx.Err() == nil && time.Since(latest) >= time.Minute {
			latest = time.Now()
			report()
		}
	}
}
