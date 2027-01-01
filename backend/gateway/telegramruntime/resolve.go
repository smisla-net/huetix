package telegramruntime

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/telegramdelivery"
	"github.com/smisla-net/huetix/backend/gateway/telegramsettings"
)

// NewResolver resolves only the exact active project route and credential
// from an immutable intent. Shared credentials are not a shared recipient.
// Always run the delivery store's later BeginSend fence before network I/O;
// the read snapshot below is not an authorization beyond the transaction.
func NewResolver(db *sql.DB, vault telegramsettings.Vault, shared telegramsettings.Bot, token telegramdelivery.Token) telegramdelivery.ResolveFunc {
	return func(ctx context.Context, id telegramdelivery.Identity) (telegramdelivery.Route, telegramdelivery.Token, error) {
		return resolveTelegramDelivery(ctx, db, vault, shared, token, id)
	}
}

func resolveTelegramDelivery(ctx context.Context, db *sql.DB, vault telegramsettings.Vault, shared telegramsettings.Bot, sharedToken telegramdelivery.Token, id telegramdelivery.Identity) (telegramdelivery.Route, telegramdelivery.Token, error) {
	var noRoute telegramdelivery.Route
	var noToken telegramdelivery.Token
	if id.ProjectID == "" || id.DestinationID == "" || id.Revision <= 0 || (id.Kind != telegramsettings.InvoiceCreated && id.Kind != telegramsettings.PaymentConfirmed && id.Kind != telegramsettings.SupportMessage) {
		return noRoute, noToken, telegramdelivery.ErrRevoked
	}
	if db == nil {
		return noRoute, noToken, telegramdelivery.ErrConfig
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return noRoute, noToken, telegramdelivery.ErrConfig
	}
	defer tx.Rollback()

	snap, err := telegramsettings.Load(ctx, tx, id.ProjectID)
	if errors.Is(err, telegramsettings.ErrNotFound) {
		return noRoute, noToken, telegramdelivery.ErrRevoked
	}
	if err != nil {
		return noRoute, noToken, telegramdelivery.ErrConfig
	}
	selected, bot, err := snap.Resolve(id.ProjectID, id.Kind, id.DestinationID, id.Revision)
	if errors.Is(err, telegramsettings.ErrConflict) || errors.Is(err, telegramsettings.ErrUnverified) {
		return noRoute, noToken, telegramdelivery.ErrRevoked
	}
	if err != nil {
		return noRoute, noToken, telegramdelivery.ErrConfig
	}
	// Only financial events enter the payment capture projection. Support
	// admission is instead fenced by the live route and web policy at claim.
	if id.Kind != telegramsettings.SupportMessage {
		var bound bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_notify.project_bindings
 WHERE project_id=$1 AND event_kind=$2 AND destination_id=$3 AND revision=$4)`,
			id.ProjectID, id.Kind, id.DestinationID, id.Revision).Scan(&bound)
		if err != nil {
			return noRoute, noToken, telegramdelivery.ErrConfig
		}
		if !bound {
			return noRoute, noToken, telegramdelivery.ErrRevoked
		}
	}

	result := telegramdelivery.Route{
		Identity: id, ChatID: selected.ChatID, ThreadID: selected.ThreadID, Locale: selected.Locale,
		BotMode: bot.Mode, BotID: bot.ID, CredentialGeneration: bot.Generation,
	}
	switch bot.Mode {
	case telegramsettings.Global:
		if shared.Mode != telegramsettings.Global || shared.ID <= 0 || shared.ID >= 1<<52 || shared.Generation <= 0 || sharedToken == noToken {
			return noRoute, noToken, telegramdelivery.ErrConfig
		}
		if shared != bot {
			return noRoute, noToken, telegramdelivery.ErrRevoked
		}
		if tx.Commit() != nil {
			return noRoute, noToken, telegramdelivery.ErrConfig
		}
		return result, sharedToken, nil
	case telegramsettings.Project:
		sealed, err := telegramsettings.LoadProjectCredential(ctx, tx, id.ProjectID, bot)
		if err != nil {
			return noRoute, noToken, telegramdelivery.ErrConfig
		}
		// Do not hold the MVCC read transaction during decryption or HTTP.
		if tx.Commit() != nil {
			return noRoute, noToken, telegramdelivery.ErrConfig
		}
		raw, err := vault.Open(id.ProjectID, bot, sealed)
		if err != nil {
			return noRoute, noToken, telegramdelivery.ErrConfig
		}
		defer clear(raw)
		token, err := telegramdelivery.NewToken(string(raw))
		if err != nil {
			return noRoute, noToken, telegramdelivery.ErrConfig
		}
		return result, token, nil
	default:
		return noRoute, noToken, telegramdelivery.ErrConfig
	}
}
