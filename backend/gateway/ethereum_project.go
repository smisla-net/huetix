package gateway

import (
	"context"
	"database/sql"
	"errors"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/smisla-net/huetix/backend/gateway/ethrail"
)

var (
	errEthereumRecipientInvalid = errors.New("invalid Ethereum receiving address")
	errEthereumRecipientTaken   = errors.New("Ethereum receiving address already assigned")
	errEthereumCallbackNotReady = errors.New("Ethereum callback profile not ready")
)

type ethProjectState struct {
	Raw, Display       string
	CallbackCompatible bool
}

func (rt *ethRuntime) projectState(ctx context.Context, project string) (ethProjectState, error) {
	var r ethProjectState
	err := rt.db.QueryRowContext(ctx, `
SELECT coalesce(a.recipient_hex,''),coalesce(a.recipient_display,''),COALESCE(c.eth_profile='epusdt-ethereum-v1' AND (c.destination,c.signing_key)=(live.destination,live.signing_key),false)
FROM huetix_m0.projects p
LEFT JOIN huetix_m0.eth_recipients a ON (a.project_id,a.recipient_hex)=(p.id,p.current_eth_recipient)
LEFT JOIN huetix_m0.callback_versions c ON (c.project_id,c.version)=(p.id,p.eth_callback_version)
LEFT JOIN huetix_m0.callback_versions live ON (live.project_id,live.version)=(p.id,p.callback_version)
WHERE p.id=$1`, project).Scan(&r.Raw, &r.Display, &r.CallbackCompatible)
	return r, err
}

// setProjectEthereum runs inside an authenticated, project-locked owner
// transaction. It does not contact the provider while that lock is held.
func (rt *ethRuntime) setProjectEthereum(ctx context.Context, tx *sql.Tx, project, input string, optIn bool) error {
	raw, display, err := ethrail.Recipient(input)
	if err != nil {
		return errEthereumRecipientInvalid
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.eth_recipients(project_id,recipient_hex,recipient_display)
VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, project, raw, display)
	if err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.ConstraintName == "evm_address_historical_owner" {
			return errEthereumRecipientTaken
		}
		return err
	}
	var holder, canonical string
	err = tx.QueryRowContext(ctx, `SELECT project_id,recipient_display FROM huetix_m0.eth_recipients WHERE recipient_hex=$1`, raw).Scan(&holder, &canonical)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if holder != project || canonical != display {
		return errEthereumRecipientTaken
	}
	if _, err = tx.ExecContext(ctx, `UPDATE huetix_m0.projects SET current_eth_recipient=$2 WHERE id=$1`, project, raw); err != nil {
		return err
	}
	if !optIn {
		_, err = tx.ExecContext(ctx, `UPDATE huetix_m0.projects SET eth_callback_version=NULL WHERE id=$1`, project)
		return err
	}
	var dest, key string
	err = tx.QueryRowContext(ctx, `SELECT c.destination,c.signing_key FROM huetix_m0.projects p
JOIN huetix_m0.callback_versions c ON (c.project_id,c.version)=(p.id,p.callback_version) WHERE p.id=$1`, project).Scan(&dest, &key)
	if errors.Is(err, sql.ErrNoRows) {
		return errEthereumCallbackNotReady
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
 ON (c.project_id,c.version)=(p.id,p.eth_callback_version)
 WHERE p.id=$1 AND c.eth_profile='epusdt-ethereum-v1' AND c.destination=$2 AND c.signing_key=$3)`, project, dest, key).Scan(&same)
	if err != nil || same {
		return err
	}
	var version int64
	err = tx.QueryRowContext(ctx, `
INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,eth_profile)
SELECT $1,coalesce(max(version),0)+1,$2,$3,'epusdt-ethereum-v1' FROM huetix_m0.callback_versions WHERE project_id=$1
RETURNING version`, project, dest, key).Scan(&version)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE huetix_m0.projects SET eth_callback_version=$2 WHERE id=$1`, project, version)
	return err
}
