package owner

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/telegramdelivery"
	"github.com/smisla-net/huetix/backend/gateway/telegramsettings"
	"github.com/smisla-net/huetix/backend/gateway/telegramteststore"
)

// TelegramPendingCheck verifies persistence of the exact, still pending proof.
type TelegramPendingCheck func(context.Context, *sql.Tx, telegramteststore.AttemptID, telegramteststore.Scope, telegramsettings.Snapshot) error

// NewTelegramVerificationPG ties the stock owner/settings transactions to a
// separate rate-limited synthetic Telegram proof. No financial table is
// mutated. The supplied transport must have no fallback recipient.
func NewTelegramVerificationPG(db *sql.DB, configOwner string, shared telegramsettings.Bot, sharedToken telegramdelivery.Token, vault telegramsettings.Vault, transport *telegramdelivery.Transport, check TelegramPendingCheck) (*TelegramProjectVerification, error) {
	if db == nil || configOwner == "" || transport == nil || check == nil {
		return nil, ErrTelegramProjectInvalid
	}
	sender := telegramdelivery.PGStore{DB: db}
	return &TelegramProjectVerification{
		Prepare: func(ctx context.Context, tx *sql.Tx, project, actor string, in TelegramTestInput) (TelegramPreparedTest, error) {
			if actor != configOwner || in.ExpectedRevision == nil {
				return TelegramPreparedTest{}, ErrNotFound
			}
			if _, err := tx.ExecContext(ctx, `SET LOCAL lock_timeout = '125ms'`); err != nil {
				return TelegramPreparedTest{}, err
			}
			snapshot, err := telegramsettings.LoadOwned(ctx, tx, project, actor)
			if err != nil {
				return TelegramPreparedTest{}, telegramProofError(err)
			}
			var now time.Time
			if err = tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
				return TelegramPreparedTest{}, err
			}
			challenge, code, err := snapshot.BeginTest(*in.ExpectedRevision, in.DestinationID, actor, now)
			if err != nil {
				return TelegramPreparedTest{}, telegramProofError(err)
			}
			var route telegramdelivery.Route
			for _, stored := range snapshot.Routes {
				if stored.ID != in.DestinationID {
					continue
				}
				if stored.Active {
					return TelegramPreparedTest{}, ErrTelegramTestUnverified
				}
				route = telegramdelivery.Route{Identity: telegramdelivery.Identity{ProjectID: project, DestinationID: stored.ID, Kind: "invoice.created", Revision: stored.Revision},
					ChatID: stored.ChatID, ThreadID: stored.ThreadID, BotID: snapshot.Bot.ID, CredentialGeneration: snapshot.Bot.Generation, BotMode: string(snapshot.Bot.Mode), Locale: stored.Locale}
				break
			}
			var token telegramdelivery.Token
			switch snapshot.Bot.Mode {
			case telegramsettings.Global:
				if shared != snapshot.Bot || sharedToken == (telegramdelivery.Token{}) {
					return TelegramPreparedTest{}, ErrTelegramTestUnverified
				}
				token = sharedToken
			case telegramsettings.Project:
				sealed, err := telegramsettings.LoadProjectCredential(ctx, tx, project, snapshot.Bot)
				if err != nil {
					return TelegramPreparedTest{}, telegramProofError(err)
				}
				raw, err := vault.Open(project, snapshot.Bot, sealed)
				if err != nil {
					return TelegramPreparedTest{}, ErrTelegramTestUnverified
				}
				token, err = telegramdelivery.NewToken(string(raw))
				clear(raw)
				if err != nil {
					return TelegramPreparedTest{}, ErrTelegramTestUnverified
				}
			default:
				return TelegramPreparedTest{}, ErrTelegramTestUnverified
			}
			id, err := telegramteststore.ReserveTx(ctx, tx, challenge)
			if err != nil {
				return TelegramPreparedTest{}, telegramProofError(err)
			}
			scope := telegramteststore.Scope{ProjectID: project, DestinationID: in.DestinationID, Actor: actor}
			var once sync.Once
			return TelegramPreparedTest{ChallengeID: id, Send: func(ctx context.Context) TelegramTestResult {
				result := TelegramTestUnknown
				once.Do(func() {
					outcome, sendErr := sender.TestGuarded(ctx, transport, route, token, code.ForSyntheticMessage(), func(ctx context.Context) error {
						return withTelegramProofProject(ctx, db, scope, func(ctx context.Context, tx *sql.Tx, current telegramsettings.Snapshot) error {
							return check(ctx, tx, id, scope, current)
						})
					})
					statusCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
					defer cancel()
					accepted := sendErr == nil && outcome.State == telegramdelivery.Delivered && outcome.MessageID > 0
					uncertain := sendErr != nil || outcome.State == telegramdelivery.Unknown
					err := withTelegramProofProject(statusCtx, db, scope, func(ctx context.Context, tx *sql.Tx, current telegramsettings.Snapshot) error {
						if accepted {
							return telegramteststore.RecordAccepted(ctx, tx, id, scope, current, route.ChatID, route.ThreadID, outcome.MessageID)
						}
						return telegramteststore.RecordFailed(ctx, tx, id, scope, uncertain)
					})
					if err != nil {
						return
					}
					if accepted {
						result = TelegramTestAccepted
					} else if !uncertain {
						result = TelegramTestRejected
					}
				})
				return result
			}}, nil
		},
		Confirm: func(ctx context.Context, tx *sql.Tx, project, actor string, in TelegramConfirmInput) (TelegramProjectView, error) {
			if actor != configOwner || in.ExpectedRevision == nil {
				return TelegramProjectView{}, ErrNotFound
			}
			if _, err := tx.ExecContext(ctx, `SET LOCAL lock_timeout = '125ms'`); err != nil {
				return TelegramProjectView{}, err
			}
			current, err := telegramsettings.LoadOwned(ctx, tx, project, actor)
			if err != nil {
				return TelegramProjectView{}, telegramProofError(err)
			}
			if current.Bot.Mode == telegramsettings.Global && current.Bot != shared {
				return TelegramProjectView{}, ErrTelegramTestUnverified
			}
			scope := telegramteststore.Scope{ProjectID: project, DestinationID: in.DestinationID, Actor: actor}
			next, err := telegramteststore.Consume(ctx, tx, in.ChallengeID, scope, *in.ExpectedRevision, current, in.Code)
			if err != nil {
				return TelegramProjectView{}, telegramProofError(err)
			}
			if err = telegramsettings.SaveOwned(ctx, tx, project, actor, current.Revision, next, nil); err != nil {
				return TelegramProjectView{}, telegramProofError(err)
			}
			return telegramView(next, shared), nil
		},
	}, nil
}

func withTelegramProofProject(ctx context.Context, db *sql.DB, scope telegramteststore.Scope, run func(context.Context, *sql.Tx, telegramsettings.Snapshot) error) error {
	ctx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout = '125ms'`); err != nil {
		return err
	}
	var project string
	if err = tx.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 AND owner_username=$2 FOR UPDATE`, scope.ProjectID, scope.Actor).Scan(&project); err != nil {
		return err
	}
	current, err := telegramsettings.LoadOwned(ctx, tx, project, scope.Actor)
	if err != nil {
		return err
	}
	if err = run(ctx, tx, current); err != nil {
		return err
	}
	return tx.Commit()
}

func telegramProofError(err error) error {
	switch {
	case errors.Is(err, telegramteststore.ErrRate):
		return ErrTelegramTestThrottled
	case errors.Is(err, telegramsettings.ErrUnverified):
		return ErrTelegramTestUnverified
	default:
		return telegramSettingsError(err)
	}
}
