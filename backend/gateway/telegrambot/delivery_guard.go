package telegrambot

import (
	"context"
	"database/sql"
	"errors"

	"github.com/smisla-net/huetix/backend/gateway/telegramdelivery"
)

// DeliveryGate coordinates command replies with project notifications for the
// same physical bot. Local-only installations retain their receiver backoff.
type DeliveryGate struct {
	gate *telegramdelivery.BotSendGate
	db   *sql.DB
}

func OpenDeliveryGate(ctx context.Context, db *sql.DB) (*DeliveryGate, error) {
	gate, err := telegramdelivery.OpenBotSendGate(ctx, db)
	if err != nil {
		return nil, ErrUnavailable
	}
	return &DeliveryGate{gate: gate, db: db}, nil
}

// TryAcquire precedes any command inbox completion or outbound call. Finish
// reports the first provider 429 in a batch. A local failure never masquerades
// as Telegram having accepted a reply.
func (g *DeliveryGate) TryAcquire(ctx context.Context, botID int64) (finish func(context.Context, bool, error) error, acquired bool, err error) {
	if g == nil || g.gate == nil {
		return nil, false, ErrUnavailable
	}
	reservation, acquired, err := g.gate.Reserve(ctx, botID)
	if err != nil {
		return nil, false, ErrUnavailable
	}
	if !acquired {
		return nil, false, nil
	}
	return func(ctx context.Context, attempted bool, callErr error) error {
		var provider *callError
		rateLimited := errors.As(callErr, &provider) && provider.status == 429
		if rateLimited {
			tx, err := g.db.BeginTx(ctx, nil)
			if err != nil {
				return ErrUnavailable
			}
			defer tx.Rollback()
			if reservation.FinishFlood(ctx, tx, provider.retry) != nil {
				return ErrUnavailable
			}
			// This status and the physical bot deadline have one commit.
			_, err = tx.ExecContext(ctx, `INSERT INTO huetix_telegram_bot.send_pause(bot_id,resume_at)
                VALUES($1,CASE WHEN $2::bigint BETWEEN 1 AND 86400 THEN clock_timestamp()+$2::bigint*interval '1 second' END)
                ON CONFLICT(bot_id) DO UPDATE SET resume_at=EXCLUDED.resume_at`, botID, provider.retry)
			if err != nil || tx.Commit() != nil {
				return ErrUnavailable
			}
			return nil
		}
		if reservation.Finish(ctx, attempted, false, 0) != nil {
			return ErrUnavailable
		}
		return nil
	}, true, nil
}
