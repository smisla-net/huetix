package grantstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

const readFixtureA = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const readFixtureB = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

type readFixture struct {
	admitted                       bool
	catalogErr, dataErr, streamErr error
	data                           [][]driver.Value
	stages                         []string
	project                        string
}

type simulatedReadState string

func (s simulatedReadState) Error() string {
	return "opaque fixture SQL diagnostic must never be returned"
}
func (s simulatedReadState) SQLState() string { return string(s) }

func (f *readFixture) Driver() driver.Driver                        { return f }
func (f *readFixture) Connect(context.Context) (driver.Conn, error) { return f, nil }
func (f *readFixture) Open(string) (driver.Conn, error)             { return nil, errors.New("expected connector") }
func (f *readFixture) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("expected direct query")
}
func (f *readFixture) Close() error { return nil }
func (f *readFixture) Begin() (driver.Tx, error) {
	return nil, errors.New("expected explicit read-only begin")
}
func (f *readFixture) BeginTx(_ context.Context, options driver.TxOptions) (driver.Tx, error) {
	if !options.ReadOnly || options.Isolation != driver.IsolationLevel(sql.LevelRepeatableRead) {
		return nil, errors.New("fixture requires repeatable read only")
	}
	f.stages = append(f.stages, "begin")
	return f, nil
}
func (f *readFixture) Commit() error   { return nil }
func (f *readFixture) Rollback() error { return nil }
func (f *readFixture) ExecContext(_ context.Context, SQL string, args []driver.NamedValue) (driver.Result, error) {
	if SQL != "SET LOCAL search_path = pg_catalog, pg_temp" || len(args) != 0 {
		return nil, errors.New("unexpected execution")
	}
	f.stages = append(f.stages, "path")
	return driver.RowsAffected(0), nil
}
func (f *readFixture) QueryContext(_ context.Context, SQL string, args []driver.NamedValue) (driver.Rows, error) {
	switch SQL {
	case readAdmitV1:
		if len(args) != 0 {
			return nil, errors.New("unexpected catalog args")
		}
		f.stages = append(f.stages, "catalog")
		if f.catalogErr != nil {
			return nil, f.catalogErr
		}
		return &readFixtureRows{columns: []string{"admitted"}, data: [][]driver.Value{{f.admitted}}}, nil
	case readScopedV1:
		f.stages = append(f.stages, "scope")
		if len(args) != 3 || args[0].Value != f.project || args[1].Value != "synthetic-owner" || args[2].Value != int64(0) {
			return nil, errors.New("unexpected scope args")
		}
		if f.dataErr != nil {
			return nil, f.dataErr
		}
		return &readFixtureRows{
			columns: []string{"state", "project_id", "telegram_user_id", "revision", "permission_mask"},
			data:    f.data, streamErr: f.streamErr,
		}, nil
	default:
		return nil, errors.New("unexpected query")
	}
}

type readFixtureRows struct {
	columns   []string
	data      [][]driver.Value
	streamErr error
}

func (r *readFixtureRows) Columns() []string { return r.columns }
func (r *readFixtureRows) Close() error      { return nil }
func (r *readFixtureRows) Next(dest []driver.Value) error {
	if len(r.data) == 0 {
		if r.streamErr != nil {
			e := r.streamErr
			r.streamErr = nil
			return e
		}
		return io.EOF
	}
	copy(dest, r.data[0])
	r.data = r.data[1:]
	return nil
}

func TestReadScopedV1ChecksCatalogBeforeInvocationAndSuppressesFailures(t *testing.T) {
	for _, tc := range []struct {
		name, project                  string
		admitted, scope                bool
		catalogErr, dataErr, streamErr error
		rows                           [][]driver.Value
		want                           error
	}{
		{name: "catalog refused", project: readFixtureA, want: ErrReadNotQualified},
		{name: "catalog parse fail", project: readFixtureA, catalogErr: simulatedReadState("3F000"), want: ErrReadShape},
		{name: "revoked at initialization", project: readFixtureA, admitted: true, scope: true, dataErr: simulatedReadState("42501"), want: ErrReadAccess},
		{name: "function removed after admit", project: readFixtureA, admitted: true, scope: true, dataErr: simulatedReadState("42883"), want: ErrReadShape},
		{name: "other backend failure", project: readFixtureA, admitted: true, scope: true, dataErr: simulatedReadState("XX000"), want: ErrReadDatabase},
		{name: "foreign owner sentinel", project: readFixtureA, admitted: true, scope: true,
			rows: [][]driver.Value{{"not_found", nil, nil, nil, nil}}, want: ErrReadNotFound},
		{name: "wrong actual returned project", project: readFixtureA, admitted: true, scope: true,
			rows: [][]driver.Value{{"scoped", readFixtureB, int64(17), int64(1), int64(4)}}, want: ErrReadResult},
		{name: "buffered row followed by error", project: readFixtureA, admitted: true, scope: true,
			rows: [][]driver.Value{{"scoped", readFixtureA, int64(17), int64(1), int64(4)}}, streamErr: simulatedReadState("42501"), want: ErrReadAccess},
		{name: "scoped A row", project: readFixtureA, admitted: true, scope: true,
			rows: [][]driver.Value{{"scoped", readFixtureA, int64(17), int64(1), int64(4)}}},
		{name: "scoped B empty", project: readFixtureB, admitted: true, scope: true,
			rows: [][]driver.Value{{"scoped", readFixtureB, nil, nil, nil}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &readFixture{admitted: tc.admitted, catalogErr: tc.catalogErr, dataErr: tc.dataErr, streamErr: tc.streamErr, data: tc.rows, project: tc.project}
			db := sql.OpenDB(f)
			defer db.Close()
			ctx := t.Context()
			tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			page, got := ReadScopedV1(ctx, tx, tc.project, "synthetic-owner", 0)
			wantStages := []string{"begin", "path", "catalog"}
			if tc.scope {
				wantStages = append(wantStages, "scope")
			}
			if !reflect.DeepEqual(f.stages, wantStages) {
				t.Fatal("unexpected read statement sequence")
			}
			if got != tc.want {
				t.Fatal("incorrect fixed outcome category")
			}
			if got != nil {
				if page.ProjectID != "" || page.Items != nil || page.NextCursor != 0 || strings.Contains(got.Error(), "opaque fixture SQL diagnostic") {
					t.Fatal("partial page or unredacted failure escaped")
				}
				return
			}
			if page.ProjectID != tc.project || page.NextCursor != 0 || page.Items == nil {
				t.Fatal("incorrect scoped page shape")
			}
			if tc.project == readFixtureA && !reflect.DeepEqual(page.Items, []ScopedGrant{{TelegramUserID: 17, Revision: 1, PermissionMask: 4}}) {
				t.Fatal("incorrect project A item")
			}
			if tc.project == readFixtureB && len(page.Items) != 0 {
				t.Fatal("project B must be exactly empty")
			}
		})
	}
}
