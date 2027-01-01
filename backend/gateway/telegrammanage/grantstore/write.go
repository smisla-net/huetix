package grantstore

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"strings"
)

//go:embed schema.sql
var installSchemaV1 string

//go:embed write_admit_v1.sql
var admitWriteV1 string

var (
	ErrWriteConflict = errors.New("telegram grant revision conflict")
	ErrWriteResult   = errors.New("telegram grant result refused")
)

// QualifyWriteProfileV1 checks the optional read/write ACL using a stock
// repeatable-read read-only transaction. It does not invoke the setter.
func QualifyWriteProfileV1(ctx context.Context, tx *sql.Tx) error {
	return qualifyWriteV1(ctx, tx, false)
}

// QualifyCommandReadV1 checks the owner grant capability inside the ordinary
// command transaction before a command reads its exact project/user grant.
func QualifyCommandReadV1(ctx context.Context, tx *sql.Tx) error {
	return qualifyWriteV1(ctx, tx, true)
}

func qualifyWriteV1(ctx context.Context, tx *sql.Tx, changing bool) error {
	_, after, opened := strings.Cut(installSchemaV1, "AS $write$")
	body, _, closed := strings.Cut(after, "$write$;")
	if !opened || !closed || body == "" {
		return ErrReadNotQualified
	}
	return qualifyScopedV1(ctx, tx, admitCommonV1+admitWriteV1, changing, body)
}

// SetScopedV1 uses the reviewed optional setter in a stock runtime write
// transaction after the owner/CSRF authorization and project row lock. A
// successful change and its audit are both pending until the caller commits.
func SetScopedV1(ctx context.Context, tx *sql.Tx, project, owner string, user, expected int64, mask int16) (ScopedGrant, bool, error) {
	var zero ScopedGrant
	if ctx == nil || tx == nil || !readProjectID.MatchString(project) || owner == "" ||
		user <= 0 || user >= readUserMax || expected < 0 || mask < 0 || mask > 7 {
		return zero, false, ErrWriteResult
	}
	if err := qualifyWriteV1(ctx, tx, true); err != nil {
		return zero, false, err
	}
	var state string
	var revision, receivedMask sql.NullInt64
	err := tx.QueryRowContext(ctx, `
		SELECT outcome, revision, permission_mask
		FROM huetix_telegram_manage.set_project_grant($1::text,$2::text,$3::bigint,$4::bigint,$5::smallint)
	`, project, owner, user, expected, mask).Scan(&state, &revision, &receivedMask)
	if err != nil {
		return zero, false, classifyReadFailure(err)
	}
	switch state {
	case "not_found":
		return zero, false, ErrReadNotFound
	case "conflict":
		return zero, false, ErrWriteConflict
	case "unchanged":
		if !revision.Valid || revision.Int64 != expected {
			return zero, false, ErrWriteResult
		}
	case "changed":
		if !revision.Valid || revision.Int64 <= expected || revision.Int64-1 != expected {
			return zero, false, ErrWriteResult
		}
	default:
		return zero, false, ErrWriteResult
	}
	if !receivedMask.Valid || receivedMask.Int64 != int64(mask) {
		return zero, false, ErrWriteResult
	}
	return ScopedGrant{TelegramUserID: user, Revision: revision.Int64, PermissionMask: mask}, state == "changed", nil
}
