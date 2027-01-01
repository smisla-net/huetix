package networksettings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

const issuanceScope = "@coss-issuance/v1"
const maxIssuanceRevision = 9007199254740991

type Issuance struct {
	Network  string          `json:"network"`
	Revision int64           `json:"revision"`
	Enabled  map[string]bool `json:"enabled"`
}

type policyReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func issuanceMethods(network string) []string {
	switch network {
	case BSC:
		return []string{"usdt.bep20", "usdc.bep20", "bsc.bnb"}
	case TON:
		return []string{"usdt.ton", "ton.gram"}
	case TRON:
		return []string{"usdt.trc20", "tron.trx"}
	case Ethereum:
		return []string{"usdt.erc20", "usdc.erc20", "ethereum.eth"}
	default:
		return nil
	}
}

func issuanceLockID(network string) int {
	switch network {
	case BSC:
		return 1
	case TON:
		return 2
	case TRON:
		return 3
	case Ethereum:
		return 4
	default:
		return 0
	}
}

func IsIssuanceNetwork(network string) bool { return issuanceLockID(network) != 0 }

// IssuanceNetwork identifies the installation policy for a canonical method.
func IssuanceNetwork(method string) string {
	for _, network := range []string{BSC, TON, TRON, Ethereum} {
		for _, name := range issuanceMethods(network) {
			if name == method {
				return network
			}
		}
	}
	return ""
}

// The advisory transaction lock also covers first use when no preference
// row exists. It is shared by issuers and held exclusively through a write.
func lockIssuance(ctx context.Context, tx *sql.Tx, network string, exclusive bool) error {
	id := issuanceLockID(network)
	if id == 0 {
		return ErrInvalid
	}
	stmt := `SELECT pg_catalog.pg_advisory_xact_lock_shared(1149033401,$1::integer)`
	if exclusive {
		stmt = `SELECT pg_catalog.pg_advisory_xact_lock(1149033401,$1::integer)`
	}
	if _, err := tx.ExecContext(ctx, stmt, id); err != nil {
		return ErrUnavailable
	}
	return nil
}

func preferencesExist(ctx context.Context, q policyReader) (bool, error) {
	var installed bool
	if err := q.QueryRowContext(ctx, `SELECT pg_catalog.to_regclass('huetix_coss.preferences') IS NOT NULL`).Scan(&installed); err != nil {
		return false, ErrUnavailable
	}
	return installed, nil
}

func ReadIssuance(ctx context.Context, q policyReader, network string) (Issuance, error) {
	methods := issuanceMethods(network)
	if methods == nil {
		return Issuance{}, ErrInvalid
	}
	v := Issuance{Network: network, Enabled: make(map[string]bool, len(methods))}
	for _, method := range methods {
		v.Enabled[method] = true
	}
	installed, err := preferencesExist(ctx, q)
	if err != nil {
		return Issuance{}, err
	}
	if !installed {
		// Older BSC profiles may have a Workspace source but no workspace settings.
		return v, nil
	}
	var raw []byte
	err = q.QueryRowContext(ctx, `SELECT revision,settings FROM huetix_coss.preferences
	  WHERE scope=$1 AND section=$2`, issuanceScope, network).Scan(&v.Revision, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil
	}
	if err != nil || v.Revision < 1 || v.Revision > maxIssuanceRevision {
		return Issuance{}, ErrUnavailable
	}
	var saved map[string]*bool
	if json.Unmarshal(raw, &saved) != nil || len(saved) != len(methods) {
		return Issuance{}, ErrUnavailable
	}
	for _, method := range methods {
		flag := saved[method]
		if flag == nil {
			return Issuance{}, ErrUnavailable
		}
		v.Enabled[method] = *flag
	}
	return v, nil
}

// MayIssue is called in a new invoice transaction after authorized replay.
func MayIssue(ctx context.Context, tx *sql.Tx, network, method string) (bool, error) {
	if err := lockIssuance(ctx, tx, network, false); err != nil {
		return false, err
	}
	policy, err := ReadIssuance(ctx, tx, network)
	if err != nil {
		return false, err
	}
	enabled, ok := policy.Enabled[method]
	if !ok {
		return false, ErrInvalid
	}
	return enabled, nil
}

func SaveIssuance(ctx context.Context, tx *sql.Tx, network string, revision int64, values map[string]bool) (Issuance, error) {
	methods := issuanceMethods(network)
	if methods == nil || len(values) != len(methods) || revision < 0 || revision >= maxIssuanceRevision {
		return Issuance{}, ErrInvalid
	}
	for _, method := range methods {
		if _, ok := values[method]; !ok {
			return Issuance{}, ErrInvalid
		}
	}
	if err := lockIssuance(ctx, tx, network, true); err != nil {
		return Issuance{}, err
	}
	current, err := ReadIssuance(ctx, tx, network)
	if err != nil {
		return Issuance{}, err
	}
	if revision != current.Revision {
		return Issuance{}, ErrConflict
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return Issuance{}, ErrUnavailable
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO huetix_coss.preferences(scope,section,revision,settings)
	 VALUES($1,$2,$3::bigint + 1,$4::jsonb)
	 ON CONFLICT(scope,section) DO UPDATE SET revision=EXCLUDED.revision,settings=EXCLUDED.settings,
	   changed_at=clock_timestamp() WHERE huetix_coss.preferences.revision=$3::bigint`,
		issuanceScope, network, revision, string(raw))
	if err != nil {
		return Issuance{}, ErrUnavailable
	}
	n, err := result.RowsAffected()
	if err != nil {
		return Issuance{}, ErrUnavailable
	}
	if n != 1 {
		return Issuance{}, ErrConflict
	}
	return Issuance{Network: network, Revision: revision + 1, Enabled: values}, nil
}

func IssuanceWebhooks(ctx context.Context, q policyReader, username, network string) string {
	var status string
	// Observe current retries and recent acknowledgements for this owner.
	// A lookup error or absence of delivery receipts is an unknown state.
	err := q.QueryRowContext(ctx, `SELECT CASE WHEN bool_or(d.state='retry') THEN 'unavailable'
	 WHEN bool_or(d.state='delivered') THEN 'working' ELSE 'unknown' END
	 FROM huetix_m0.callback_outbox b JOIN huetix_m0.callback_delivery d USING(event_id)
	 JOIN huetix_m0.orders o USING(project_id,trade_id)
	 JOIN huetix_m0.projects p ON p.id=o.project_id
	 WHERE p.owner_username=$1 AND o.method=ANY($2::text[])
	 AND (d.state='retry' OR d.delivered_at>=statement_timestamp()-interval '1 day')`, username, issuanceMethods(network)).Scan(&status)
	if err != nil {
		return "unknown"
	}
	return status
}
