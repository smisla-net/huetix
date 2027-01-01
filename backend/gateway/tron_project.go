package gateway

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/tron"
	"github.com/smisla-net/huetix/backend/gateway/tronrail"
	"github.com/smisla-net/huetix/backend/gateway/tronscan"
)

var (
	errTRONRecipientInvalid = errors.New("invalid TRON receiving address")
	errTRONRecipientTaken   = errors.New("TRON receiving address already assigned")
	errTRONCallbackNotReady = errors.New("TRON callback profile not ready")
)

type tronProjectState struct {
	Address            tron.Address
	CallbackCompatible bool
}

func (rt *tronRuntime) projectState(ctx context.Context, project string) (tronProjectState, error) {
	var r tronProjectState
	err := rt.db.QueryRowContext(ctx, `
SELECT coalesce(a.recipient_hex,''),coalesce(a.recipient_base58,''),COALESCE(c.tron_profile='epusdt-tron-amount-v1' AND (c.destination,c.signing_key)=(live.destination,live.signing_key),false)
FROM huetix_m0.projects p
LEFT JOIN huetix_m0.tron_recipients a ON (a.project_id,a.recipient_hex)=(p.id,p.current_tron_recipient)
LEFT JOIN huetix_m0.callback_versions c ON (c.project_id,c.version)=(p.id,p.tron_callback_version)
LEFT JOIN huetix_m0.callback_versions live ON (live.project_id,live.version)=(p.id,p.callback_version)
WHERE p.id=$1`, project).Scan(&r.Address.Hex, &r.Address.Base58, &r.CallbackCompatible)
	return r, err
}

// setProjectTRON runs inside an authenticated, project-locked owner
// transaction. It does not contact the provider while that lock is held.
func (rt *tronRuntime) setProjectTRON(ctx context.Context, tx *sql.Tx, project, input string, optIn bool) error {
	a, err := tron.ParseAddress(input)
	if err != nil || a.Base58 == tronrail.USDTContract {
		return errTRONRecipientInvalid
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.tron_recipients(project_id,recipient_hex,recipient_base58)
VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, project, a.Hex, a.Base58)
	if err != nil {
		return err
	}
	var holder, canonical string
	err = tx.QueryRowContext(ctx, `SELECT project_id,recipient_base58 FROM huetix_m0.tron_recipients WHERE recipient_hex=$1`, a.Hex).Scan(&holder, &canonical)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if holder != project || canonical != a.Base58 {
		return errTRONRecipientTaken
	}
	if _, err = tx.ExecContext(ctx, `UPDATE huetix_m0.projects SET current_tron_recipient=$2 WHERE id=$1`, project, a.Hex); err != nil {
		return err
	}
	if !optIn {
		_, err = tx.ExecContext(ctx, `UPDATE huetix_m0.projects SET tron_callback_version=NULL WHERE id=$1`, project)
		return err
	}
	var dest, key string
	err = tx.QueryRowContext(ctx, `SELECT c.destination,c.signing_key FROM huetix_m0.projects p
JOIN huetix_m0.callback_versions c ON (c.project_id,c.version)=(p.id,p.callback_version) WHERE p.id=$1`, project).Scan(&dest, &key)
	if errors.Is(err, sql.ErrNoRows) {
		return errTRONCallbackNotReady
	}
	if err != nil {
		return err
	}
	// Preserve the shared live callback version and all saved orders. Each
	// opt-in explicitly reuses the receiver selected by the owner, but uses a
	// separate immutable version. A repeated identical setup is idempotent.
	var same bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM huetix_m0.projects p JOIN huetix_m0.callback_versions c
 ON (c.project_id,c.version)=(p.id,p.tron_callback_version)
 WHERE p.id=$1 AND c.tron_profile='epusdt-tron-amount-v1' AND c.destination=$2 AND c.signing_key=$3)`, project, dest, key).Scan(&same)
	if err != nil || same {
		return err
	}
	var version int64
	err = tx.QueryRowContext(ctx, `
INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,tron_profile)
SELECT $1,coalesce(max(version),0)+1,$2,$3,'epusdt-tron-amount-v1' FROM huetix_m0.callback_versions WHERE project_id=$1
RETURNING version`, project, dest, key).Scan(&version)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE huetix_m0.projects SET tron_callback_version=$2 WHERE id=$1`, project, version)
	return err
}

func (rt *tronRuntime) initWatches(ctx context.Context) {
	for ctx.Err() == nil {
		for _, method := range []string{tronrail.USDT, tronrail.TRX} {
			if !rt.issuing(method) {
				continue
			}
			bounded, stop := context.WithTimeout(ctx, 8*time.Second)
			_ = rt.initWatchOnce(bounded, method)
			stop()
		}
		t := time.NewTimer(10 * time.Second)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func (rt *tronRuntime) initWatchOnce(ctx context.Context, method string) error {
	var project, recipient string
	err := rt.db.QueryRowContext(ctx, `
SELECT p.id,p.current_tron_recipient FROM huetix_m0.projects p
WHERE p.current_tron_recipient IS NOT NULL AND NOT EXISTS (
 SELECT 1 FROM huetix_m0.tron_scan_watch w WHERE w.method=$1 AND w.recipient_hex=p.current_tron_recipient)
ORDER BY p.id LIMIT 1`, method).Scan(&project, &recipient)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// Fresh origin is legal only before the first order. RegisterWatch never
	// rewrites an existing historical watch, including after restart.
	var allowed bool
	err = rt.db.QueryRowContext(ctx, `SELECT NOT held AND retry_at<=clock_timestamp() FROM huetix_m0.tron_scan_health WHERE singleton`).Scan(&allowed)
	if err != nil || !allowed {
		return err
	}
	head, err := rt.src.Head(ctx)
	if err != nil {
		var upstream *tron.HTTPError
		if errors.As(err, &upstream) && upstream.RetryDelay() > 0 {
			_, fenceErr := rt.db.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_health SET last_error='provider_backoff',
 retry_at=greatest(retry_at,clock_timestamp()+$1::bigint*interval '1 millisecond') WHERE singleton`, upstream.RetryDelay().Milliseconds())
			return errors.Join(err, fenceErr)
		}
		return err
	}
	now := time.Now().UTC()
	if head.TimeMS < now.Add(-2*time.Minute).UnixMilli() || head.TimeMS > now.Add(5*time.Second).UnixMilli() {
		return errTRONCallbackNotReady
	}
	tx, err := rt.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var current sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT current_tron_recipient FROM huetix_m0.projects WHERE id=$1 FOR UPDATE`, project).Scan(&current)
	if err != nil || !current.Valid || current.String != recipient {
		return err
	}
	if err = tronscan.RegisterWatch(ctx, tx, method, recipient, head); err != nil {
		return err
	}
	return tx.Commit()
}
