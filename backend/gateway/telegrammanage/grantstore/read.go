package grantstore

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"regexp"
)

//go:embed read_admit_v1.sql
var admitCommonV1 string

//go:embed read_only_admit_v1.sql
var admitReadOnlyV1 string

var readAdmitV1 = admitCommonV1 + admitReadOnlyV1

//go:embed read_scoped_v1.sql
var readScopedV1 string

var (
	ErrReadNotFound     = errors.New("telegram grants project not found")
	ErrReadNotQualified = errors.New("telegram grants catalog not qualified")
	ErrReadAccess       = errors.New("telegram grants projection access unavailable")
	ErrReadShape        = errors.New("telegram grants projection shape unavailable")
	ErrReadDatabase     = errors.New("telegram grants database failure")
	ErrReadResult       = errors.New("telegram grants projection result refused")
	readProjectID       = regexp.MustCompile(`^prj_[0-9a-f]{32}$`)
)

const (
	readPageSize = 50
	readUserMax  = 1 << 52
)

type ScopedGrant struct {
	TelegramUserID int64
	Revision       int64
	PermissionMask int16
}

type ScopedGrantPage struct {
	ProjectID  string
	Items      []ScopedGrant
	NextCursor int64
}

// QualifyReadScopedV1 checks the optional list-only capability in an existing
// stock read-only snapshot. It does not read projects/grants or authorize
// any owner. The list path must run this check again on its own snapshot.
func QualifyReadScopedV1(ctx context.Context, tx *sql.Tx) error {
	return qualifyScopedV1(ctx, tx, readAdmitV1)
}

func qualifyScopedV1(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	if ctx == nil || tx == nil {
		return ErrReadNotQualified
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path = pg_catalog, pg_temp"); err != nil {
		return classifyReadFailure(err)
	}
	var admitted bool
	// This statement never invokes the optional function.
	if err := tx.QueryRowContext(ctx, query, args...).Scan(&admitted); err != nil {
		return classifyReadFailure(err)
	}
	if !admitted {
		return ErrReadNotQualified
	}
	return nil
}

// ReadScopedV1 is the bridge for an explicitly selected stock owner read.
// The caller first checks exact current schema,
// starts a REPEATABLE READ READ ONLY transaction on the stock runtime pool,
// and authenticates the current owner/project through the existing owner
// authority in that same transaction. Never pass a browser-supplied owner.
// Keep configuration/DDL work outside the selected runtime. An admitted
// catalog snapshot does not sandbox a PostgreSQL superuser or a DDL owner.
//
// A caller must commit that same read-only transaction, recheck the current
// ordinary owner session before rendering, and map all errors except a scoped
// not-found to no-store 503, with no partial list. These fixed error
// categories are safe for bounded internal diagnostics; never serialize the
// original driver/server error or raw result to the browser or logs.
func ReadScopedV1(ctx context.Context, tx *sql.Tx, project, owner string, after int64) (ScopedGrantPage, error) {
	return readScoped(ctx, tx, project, owner, after, QualifyReadScopedV1)
}

func ReadInWriteProfileV1(ctx context.Context, tx *sql.Tx, project, owner string, after int64) (ScopedGrantPage, error) {
	return readScoped(ctx, tx, project, owner, after, QualifyWriteProfileV1)
}

func readScoped(ctx context.Context, tx *sql.Tx, project, owner string, after int64,
	qualify func(context.Context, *sql.Tx) error) (ScopedGrantPage, error) {
	var zero ScopedGrantPage
	if ctx == nil || tx == nil || !readProjectID.MatchString(project) || owner == "" ||
		after < 0 || after >= readUserMax {
		return zero, ErrReadResult
	}
	if err := qualify(ctx, tx); err != nil {
		return zero, err
	}

	rows, err := tx.QueryContext(ctx, readScopedV1, project, owner, after)
	if err != nil {
		return zero, classifyReadFailure(err)
	}
	defer rows.Close()
	view := ScopedGrantPage{ProjectID: project, Items: []ScopedGrant{}}
	last := after
	var count int
	var marker string
	for rows.Next() {
		count++
		var state string
		var bound sql.NullString
		var user, revision, mask sql.NullInt64
		if err := rows.Scan(&state, &bound, &user, &revision, &mask); err != nil {
			return zero, ErrReadResult
		}
		if marker != "" || count > readPageSize+1 {
			return zero, ErrReadResult
		}
		switch state {
		case "unavailable", "not_found":
			if count != 1 || bound.Valid || user.Valid || revision.Valid || mask.Valid {
				return zero, ErrReadResult
			}
			marker = state
		case "scoped":
			if !bound.Valid || bound.String != project {
				return zero, ErrReadResult
			}
			if count == 1 && !user.Valid && !revision.Valid && !mask.Valid {
				marker = "empty"
				continue
			}
			if !user.Valid || !revision.Valid || !mask.Valid || user.Int64 <= last ||
				user.Int64 >= readUserMax || revision.Int64 <= 0 || mask.Int64 < 0 || mask.Int64 > 7 {
				return zero, ErrReadResult
			}
			last = user.Int64
			if len(view.Items) == readPageSize {
				view.NextCursor = view.Items[readPageSize-1].TelegramUserID
			} else {
				view.Items = append(view.Items, ScopedGrant{
					TelegramUserID: user.Int64, Revision: revision.Int64, PermissionMask: int16(mask.Int64),
				})
			}
		default:
			return zero, ErrReadResult
		}
	}
	if err := rows.Err(); err != nil {
		return zero, classifyReadFailure(err)
	}
	if err := rows.Close(); err != nil {
		return zero, classifyReadFailure(err)
	}
	switch {
	case marker == "not_found":
		return zero, ErrReadNotFound
	case marker == "unavailable":
		return zero, ErrReadNotQualified
	case count == 0:
		return zero, ErrReadResult
	}
	return view, nil
}

func classifyReadFailure(err error) error {
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		switch state.SQLState() {
		case "42501": // insufficient privilege; includes executor initialization
			return ErrReadAccess
		case "3F000", "42883", "42P01", "42703": // missing schema/function/relation/column
			return ErrReadShape
		}
	}
	return ErrReadDatabase
}
