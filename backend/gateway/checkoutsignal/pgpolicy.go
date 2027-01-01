package checkoutsignal

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"regexp"
)

//go:embed pgpolicy_v1.sql
var optionalPolicyV1SQL string

// ApplyOptionalPolicyV1 is installer-only, never a stock startup migration.
// The dedicated setup owner supplies a real READ COMMITTED transaction and
// verifies the result of COMMIT separately. The SQL refuses an occupied
// namespace or effective/default ACL that could pre-grant new objects.
func ApplyOptionalPolicyV1(ctx context.Context, tx *sql.Tx) error {
	if tx == nil {
		return ErrPolicyRefused
	}
	_, err := tx.ExecContext(ctx, optionalPolicyV1SQL)
	return err
}

var (
	// Intentionally one classification for missing/foreign scope, stale CAS,
	// and the nonwaiting lock refusal. There is no public policy endpoint.
	ErrPolicyRefused = errors.New("checkout collection policy refused")
	ErrPolicyStorage = errors.New("checkout collection policy unavailable")
)

var storedPolicyProject = regexp.MustCompile(`^prj_[0-9a-f]{32}$`)

// PolicySnapshot is the two durable scope revisions, not evidence of browser
// display, a payment, or covering the whole observation interval.
type PolicySnapshot struct {
	Installation CollectionPolicy
	Project      CollectionPolicy
}

// HoldScopedPolicy reads a project through the role bound by the installer to
// that one exact project. The caller owns the READ COMMITTED transaction and
// retained analytics gates, never a payment lock. An OFF snapshot grants no
// authority; an unbound role/absent scope yields ErrPolicyRefused, never ON.
func HoldScopedPolicy(ctx context.Context, tx *sql.Tx, project string) (PolicySnapshot, error) {
	var p PolicySnapshot
	if tx == nil || !storedPolicyProject.MatchString(project) {
		return p, ErrPolicyRefused
	}
	err := tx.QueryRowContext(ctx, `SELECT * FROM huetix_checkout_policy_v1.scoped_snapshot($1)`, project).Scan(
		&p.Installation.Enabled, &p.Installation.Epoch, &p.Project.Enabled, &p.Project.Epoch)
	if err = checkPolicyResult(err); err != nil {
		return PolicySnapshot{}, err
	}
	if !storedPolicyValid(p.Installation) || !storedPolicyValid(p.Project) {
		return PolicySnapshot{}, ErrPolicyStorage
	}
	return p, nil
}

// ProvisionPolicyScope permits only the explicitly scoped installation
// operator. PostgreSQL checks the exact ID on the real projects. No
// installation/project opt-in is enabled or rotated by provisioning.
func ProvisionPolicyScope(ctx context.Context, tx *sql.Tx, project string) error {
	if tx == nil || !storedPolicyProject.MatchString(project) {
		return ErrPolicyRefused
	}
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT huetix_checkout_policy_v1.provision_scope($1)`, project).Scan(&ok); err != nil {
		return ErrPolicyStorage
	}
	if !ok {
		return ErrPolicyRefused
	}
	return nil
}

// SetInstallationPolicy and SetProjectPolicy are only for the authorized,
// dedicated operator pool. There is no tenant-authenticated HTTP route.
// A returned row is no claim of COMMIT. For an uncertain COMMIT, consult
// an authorized fresh snapshot; do not blindly replay or reset a revision.
func SetInstallationPolicy(ctx context.Context, tx *sql.Tx, expected int64, enabled bool) (CollectionPolicy, error) {
	return changePolicy(ctx, tx, expected, `SELECT * FROM huetix_checkout_policy_v1.set_install($1,$2)`, expected, enabled)
}

func SetProjectPolicy(ctx context.Context, tx *sql.Tx, project string, expected int64, enabled bool) (CollectionPolicy, error) {
	if !storedPolicyProject.MatchString(project) {
		return CollectionPolicy{}, ErrPolicyRefused
	}
	return changePolicy(ctx, tx, expected, `SELECT * FROM huetix_checkout_policy_v1.set_project($1,$2,$3)`, project, expected, enabled)
}

func changePolicy(ctx context.Context, tx *sql.Tx, expected int64, q string, args ...any) (CollectionPolicy, error) {
	var p CollectionPolicy
	if tx == nil || expected <= 0 {
		return p, ErrPolicyRefused
	}
	err := tx.QueryRowContext(ctx, q, args...).Scan(&p.Enabled, &p.Epoch)
	if err = checkPolicyResult(err); err != nil {
		return CollectionPolicy{}, err
	}
	if !storedPolicyValid(p) {
		return CollectionPolicy{}, ErrPolicyStorage
	}
	return p, nil
}

func storedPolicyValid(p CollectionPolicy) bool {
	return p.Epoch > 0 && (p.Epoch < terminalEpoch || !p.Enabled)
}

func checkPolicyResult(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrPolicyRefused
	}
	if err != nil {
		return ErrPolicyStorage
	}
	return nil
}
