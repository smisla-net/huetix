package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/networksettings"
)

const maxTRONCredentialCooldowns = 32
const tronCredentialCooldownScope = "scope='tron' AND section='provider-cooldown-v1'"

func (m *workspaceSources) tronCredentialID(value string) string {
	digest := hmac.New(sha256.New, m.key)
	digest.Write([]byte("Huetix TRON provider cooldown v1\x00"))
	digest.Write([]byte(value))
	return hex.EncodeToString(digest.Sum(nil))
}

func (m *workspaceSources) requireTRONCandidate(ctx context.Context, value string) error {
	p := m.checks[networksettings.TRON]
	if time.Now().Before(p.tronCandidateHolds[sha256.Sum256([]byte(value))]) {
		return networksettings.ErrUnavailable
	}
	var held bool
	err := m.db.QueryRowContext(ctx, `SELECT coalesce((
		SELECT (settings->>$1)::timestamptz > clock_timestamp()
		FROM huetix_coss.preferences WHERE `+tronCredentialCooldownScope+`
	),false)`, m.tronCredentialID(value)).Scan(&held)
	if err != nil || held {
		return networksettings.ErrUnavailable
	}
	return nil
}

func lockTRONCredentialCooldowns(ctx context.Context, tx *sql.Tx) (map[string]time.Time, time.Time, error) {
	_, err := tx.ExecContext(ctx, `INSERT INTO huetix_coss.preferences(scope,section,revision,settings)
		VALUES('tron','provider-cooldown-v1',1,'{}'::jsonb) ON CONFLICT(scope,section) DO NOTHING`)
	if err != nil {
		return nil, time.Time{}, networksettings.ErrUnavailable
	}
	var raw []byte
	var now time.Time
	err = tx.QueryRowContext(ctx, `SELECT settings,clock_timestamp()
		FROM huetix_coss.preferences WHERE `+tronCredentialCooldownScope+` FOR UPDATE`).Scan(&raw, &now)
	deadlines := make(map[string]time.Time)
	if err != nil || json.Unmarshal(raw, &deadlines) != nil || deadlines == nil || len(deadlines) > maxTRONCredentialCooldowns {
		return nil, time.Time{}, networksettings.ErrUnavailable
	}
	for key, deadline := range deadlines {
		if !deadline.After(now) {
			delete(deadlines, key)
		}
	}
	return deadlines, now, nil
}

func saveTRONCredentialCooldowns(ctx context.Context, tx *sql.Tx, deadlines map[string]time.Time) error {
	if len(deadlines) > maxTRONCredentialCooldowns {
		return networksettings.ErrUnavailable
	}
	wire, err := json.Marshal(deadlines)
	if err != nil {
		return networksettings.ErrUnavailable
	}
	if _, err := tx.ExecContext(ctx, `UPDATE huetix_coss.preferences
		SET settings=$1::jsonb,changed_at=clock_timestamp() WHERE `+tronCredentialCooldownScope, string(wire)); err != nil {
		return networksettings.ErrUnavailable
	}
	return nil
}

func (m *workspaceSources) rememberTRONCandidateHold(ctx context.Context, value string, delay time.Duration) error {
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), 750*time.Millisecond)
	defer cancel()
	tx, err := m.db.BeginTx(bounded, nil)
	if err != nil {
		return networksettings.ErrUnavailable
	}
	defer tx.Rollback()
	deadlines, now, err := lockTRONCredentialCooldowns(bounded, tx)
	if err != nil {
		return err
	}
	key := m.tronCredentialID(value)
	deadline := now.Add(min(delay, 24*time.Hour))
	if deadline.After(deadlines[key]) {
		deadlines[key] = deadline
	}
	if err := saveTRONCredentialCooldowns(bounded, tx, deadlines); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return networksettings.ErrUnavailable
	}
	return nil
}

// activateTRONCredential runs after the credential revision CAS in the same
// transaction. A failed switch retains the old credential and all its state.
func (m *workspaceSources) activateTRONCredential(ctx context.Context, tx *sql.Tx, previous, candidate string, outgoingQuota time.Time) error {
	deadlines, now, err := lockTRONCredentialCooldowns(ctx, tx)
	if err != nil {
		return err
	}
	if deadlines[m.tronCredentialID(candidate)].After(now) {
		return networksettings.ErrUnavailable
	}
	if previous == "" {
		return nil
	}

	var quotaFailure bool
	var retry sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT NOT held AND last_error='provider_backoff',
		CASE WHEN retry_at>clock_timestamp() THEN retry_at END
		FROM huetix_m0.tron_scan_health WHERE singleton FOR UPDATE`).Scan(&quotaFailure, &retry)
	if err != nil {
		return networksettings.ErrUnavailable
	}
	if quotaFailure && retry.Valid && retry.Time.After(outgoingQuota) {
		outgoingQuota = retry.Time
	}
	key := m.tronCredentialID(previous)
	if outgoingQuota.After(now) && outgoingQuota.After(deadlines[key]) {
		deadlines[key] = outgoingQuota
		if err := saveTRONCredentialCooldowns(ctx, tx, deadlines); err != nil {
			return err
		}
	}
	if !quotaFailure {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE huetix_m0.tron_scan_health
		SET last_error='',retry_at='-infinity',checked_at=NULL WHERE singleton`); err != nil {
		return networksettings.ErrUnavailable
	}
	return nil
}
