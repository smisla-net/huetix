package owner

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strconv"

	"github.com/smisla-net/huetix/backend/gateway/telegramsettings"
)

// TelegramSettingsStore isolates persistence. SaveOwned is executed in the exact
// ordinary owner project transaction and must replace its derived bindings
// atomically. Returning any error rolls that transaction back in the caller.
type TelegramSettingsStore struct {
	LoadOwned func(context.Context, telegramsettings.DBTX, string, string) (telegramsettings.Snapshot, error)
	SaveOwned func(context.Context, *sql.Tx, string, string, int64, telegramsettings.Snapshot, *telegramsettings.SealedCredential) error
}

// ownerUsername is the same server-configured authenticated account used by
// the mounted owner service. It is never taken from the settings request body.
func NewTelegramSettingsBackend(db *sql.DB, store TelegramSettingsStore, ownerUsername string, global telegramsettings.Bot, vault telegramsettings.Vault) (*TelegramProjectAPI, error) {
	if db == nil || ownerUsername == "" || store.LoadOwned == nil || store.SaveOwned == nil ||
		(global != (telegramsettings.Bot{}) && (global.Mode != telegramsettings.Global || global.ID <= 0 || global.ID >= 1<<52 || global.Generation <= 0)) {
		return nil, ErrTelegramProjectInvalid
	}
	return &TelegramProjectAPI{
		Read: func(ctx context.Context, project, user string) (TelegramProjectView, error) {
			if user != ownerUsername {
				return TelegramProjectView{}, ErrNotFound
			}
			// Scope and snapshot are read in one operation, not check-then-read.
			s, e := store.LoadOwned(ctx, db, project, ownerUsername)
			if e != nil {
				return TelegramProjectView{}, telegramSettingsError(e)
			}
			if s.ProjectID != project {
				return TelegramProjectView{}, ErrTelegramProjectInvalid
			}
			return telegramView(s, global), nil
		},
		Replace: func(ctx context.Context, tx *sql.Tx, project string, u TelegramProjectUpdate) (TelegramProjectView, error) {
			if tx == nil {
				return TelegramProjectView{}, ErrTelegramProjectInvalid
			}
			s, e := store.LoadOwned(ctx, tx, project, ownerUsername)
			if e != nil {
				return TelegramProjectView{}, telegramSettingsError(e)
			}
			if s.ProjectID != project {
				return TelegramProjectView{}, ErrTelegramProjectInvalid
			}
			next, sealed, e := telegramReplace(s, global, vault, u)
			if e != nil {
				return TelegramProjectView{}, telegramSettingsError(e)
			}
			if e = store.SaveOwned(ctx, tx, project, ownerUsername, s.Revision, next, sealed); e != nil {
				return TelegramProjectView{}, telegramSettingsError(e)
			}
			return telegramView(next, global), nil
		},
	}, nil
}

func telegramSettingsError(e error) error {
	switch {
	case errors.Is(e, telegramsettings.ErrInvalid), errors.Is(e, telegramsettings.ErrSecret):
		return ErrTelegramProjectInvalid
	case errors.Is(e, telegramsettings.ErrConflict):
		return ErrTelegramProjectConflict
	case errors.Is(e, telegramsettings.ErrNotFound):
		return ErrNotFound
	default:
		return e
	}
}

func telegramReplace(s telegramsettings.Snapshot, global telegramsettings.Bot, vault telegramsettings.Vault, u TelegramProjectUpdate) (telegramsettings.Snapshot, *telegramsettings.SealedCredential, error) {
	if !telegramProjectUpdateValid(u) || *u.Revision == math.MaxInt64 {
		return telegramsettings.Snapshot{}, nil, telegramsettings.ErrInvalid
	}
	if *u.Revision != s.Revision {
		return telegramsettings.Snapshot{}, nil, telegramsettings.ErrConflict
	}
	routes := make([]telegramsettings.Destination, 0, len(u.Destinations))
	for _, r := range u.Destinations {
		chat, topic, e := telegramsettings.ParseIDs(r.ChatID, r.TopicID)
		if e != nil {
			return telegramsettings.Snapshot{}, nil, e
		}
		routes = append(routes, telegramsettings.Destination{ID: r.ID, ChatID: chat, ThreadID: topic, Locale: r.Locale, InvoiceCreated: r.InvoiceCreated, PaymentConfirmed: r.PaymentConfirmed, SupportMessage: r.SupportMessage})
	}
	bot := global
	var sealed *telegramsettings.SealedCredential
	if u.BotMode == telegramsettings.Project {
		bot = s.Bot
		if u.BotToken != nil {
			raw := []byte(*u.BotToken)
			defer clear(raw)
			var e error
			bot, sealed, e = vault.SealForStore(s.ProjectID, s.Revision+1, raw)
			if e != nil {
				return telegramsettings.Snapshot{}, nil, e
			}
		} else if bot.Mode != telegramsettings.Project {
			return telegramsettings.Snapshot{}, nil, telegramsettings.ErrInvalid
		}
	}
	next, e := s.Replace(*u.Revision, bot, routes)
	if e != nil {
		return telegramsettings.Snapshot{}, nil, e
	}
	return next, sealed, nil
}

func telegramView(s telegramsettings.Snapshot, global telegramsettings.Bot) TelegramProjectView {
	mode := s.Bot.Mode
	if mode == "" {
		mode = telegramsettings.Global
	}
	configured := s.Bot.ID > 0
	if mode == telegramsettings.Global {
		configured = global.ID > 0 && (s.Bot.ID == 0 || s.Bot == global)
	}
	out := TelegramProjectView{Revision: s.Revision, BotMode: mode, BotConfigured: configured, Destinations: make([]TelegramDestinationView, 0, len(s.Routes))}
	for _, r := range s.Routes {
		topic := ""
		if r.ThreadID != 0 {
			topic = strconv.FormatInt(r.ThreadID, 10)
		}
		out.Destinations = append(out.Destinations, TelegramDestinationView{TelegramDestinationFields: TelegramDestinationFields{
			ID: r.ID, ChatID: strconv.FormatInt(r.ChatID, 10), TopicID: topic, Locale: r.Locale, InvoiceCreated: r.InvoiceCreated, PaymentConfirmed: r.PaymentConfirmed, SupportMessage: r.SupportMessage,
		}, Active: r.Active && configured})
	}
	return out
}
