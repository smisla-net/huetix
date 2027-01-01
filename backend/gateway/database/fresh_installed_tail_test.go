package database

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestFreshProjectEventsInstallTarget(t *testing.T) {
	type wrapped struct{ *sql.Conn }
	for _, target := range []InstallTarget{nil, (*sql.Conn)(nil), (*sql.DB)(nil), wrapped{&sql.Conn{}}} {
		if ValidInstallTarget(target) {
			t.Fatal("non-stock or nil install target")
		}
	}
	if !ValidInstallTarget(&sql.Conn{}) || !ValidInstallTarget(&sql.DB{}) {
		t.Fatal("stock install target refused")
	}
}

// Drives actual stock migration orchestration. The driver only stands in
// for PG responses; authenticated PostgreSQL and HTTP remain separate gates.
func TestFreshManualFiatOwnerPolicyInstalledTailSequence(t *testing.T) {
	ctx := context.Background()
	steps := make([]Step, 22)
	for i := range steps {
		steps[i] = Step{Name: fmt.Sprintf("stock-%d", i+1), DDL: "test step"}
	}
	for _, tc := range []struct {
		name               string
		existing           int
		lock, projectionOK bool
		wantErr            error
		commits            []int
	}{
		{"new", 0, true, true, nil, []int{16, 21, 22}},
		{"prepare_events", 0, true, true, nil, []int{16, 16, 21, 22}},
		{"prepare_events_refused", 0, true, true, errFreshInstallEvents, []int{16}},
		{"prepare_events_existing", 16, true, true, errFreshInstallBase, nil},
		{"prepare_events_busy", 0, false, true, errFreshInstallFence, nil},
		{"prior_16", 16, true, true, errFreshInstallBase, nil},
		{"prior_22", 22, true, true, errFreshInstallBase, nil},
		{"occupied_fence", 0, false, true, errFreshInstallFence, nil},
		{"projection_rollback", 0, true, false, errFreshInstallLast, []int{16, 21}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &freshTestConn{committed: tc.existing, lockAvailable: tc.lock}
			db := sql.OpenDB(freshTestConnector{d})
			defer db.Close()
			conn, err := db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			checks := func(floor, target int) InstalledTailChecks {
				return InstalledTailChecks{
					BeforeLedger: func(context.Context, *sql.Tx, string) error {
						if d.committed != floor {
							t.Fatalf("not a committed predecessor: %d vs %d", d.committed, floor)
						}
						return nil
					},
					Preflight: func(_ context.Context, _ *sql.Tx, _ string, n int) error {
						if n != floor {
							t.Fatalf("wrong predecessor: %d", n)
						}
						return nil
					},
					BeforeStep: func(_ context.Context, _ *sql.Tx, _ string, n int) error {
						if n != d.pending+1 || n > target {
							t.Fatalf("wrong next step: %d", n)
						}
						return nil
					},
					BeforeCommit: func(_ context.Context, tx *sql.Tx, _ string, n int) error {
						if n != target || d.pending != target || d.committed != floor {
							t.Fatal("wrong precommit snapshot")
						}
						if n == 22 {
							if _, err := tx.ExecContext(ctx, "test read projection"); err != nil {
								return err
							}
							if !tc.projectionOK {
								return errors.New("test decline")
							}
						}
						return nil
					},
				}
			}
			first := FreshInstalledTail{steps[:21], checks(16, 21)}
			last := FreshInstalledTail{steps, checks(21, 22)}
			if strings.HasPrefix(tc.name, "prepare_events") {
				calls := 0
				err = MigrateFreshWithProjectEvents(ctx, conn, "huetix_runtime", steps[:16], first, last, func() error {
					calls++
					if calls != 1 || !d.locked || d.inTx || d.committed != 16 {
						t.Fatal("project preparation outside the single locked V16 window")
					}
					if tc.wantErr == errFreshInstallEvents {
						return errors.New("private preparation failure")
					}
					tx, e := conn.BeginTx(ctx, nil)
					if e != nil {
						return e
					}
					return tx.Commit()
				})
				if (calls == 1) != (tc.lock && tc.existing == 0) {
					t.Fatal("project preparation did not respect fresh admission")
				}
			} else {
				err = MigrateFreshWithInstalledTails(ctx, conn, "huetix_runtime", steps[:16], first, last)
			}
			if !errors.Is(err, tc.wantErr) || !slices.Equal(d.commits, tc.commits) || !d.closed || d.opens != 1 ||
				d.projected != (tc.wantErr == nil) || d.inTx || ((tc.existing != 0 || !tc.lock) && d.ddl != 0) {
				t.Fatalf("err=%v commits=%v projected=%v ddl=%d closed=%v opens=%d inTx=%v", err, d.commits, d.projected, d.ddl, d.closed, d.opens, d.inTx)
			}
		})
	}
}

type freshTestConnector struct{ *freshTestConn }

func (d freshTestConnector) Connect(context.Context) (driver.Conn, error) {
	d.opens++
	if d.opens != 1 {
		return nil, errors.New("reconnection refused")
	}
	return d.freshTestConn, nil
}
func (d freshTestConnector) Driver() driver.Driver          { return d }
func (freshTestConnector) Open(string) (driver.Conn, error) { return nil, errors.ErrUnsupported }

type freshTestConn struct {
	lockAvailable, locked, inTx, closed, projected, pendingProjection bool
	committed, pending, ddl, opens                                    int
	commits                                                           []int
}

func (d *freshTestConn) Close() error                      { d.closed = true; return nil }
func (*freshTestConn) Begin() (driver.Tx, error)           { return nil, errors.ErrUnsupported }
func (*freshTestConn) Prepare(string) (driver.Stmt, error) { return nil, errors.ErrUnsupported }
func (d *freshTestConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	if !d.locked || d.inTx {
		return nil, errors.New("incorrect session")
	}
	d.inTx, d.pending = true, d.committed
	return d, nil
}
func (d *freshTestConn) Commit() error {
	d.inTx, d.committed, d.projected = false, d.pending, d.pendingProjection
	d.commits = append(d.commits, d.committed)
	return nil
}
func (d *freshTestConn) Rollback() error {
	d.inTx, d.pending, d.pendingProjection = false, d.committed, d.projected
	return nil
}
func (d *freshTestConn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if !d.locked || !d.inTx {
		return nil, errors.New("unfenced exec")
	}
	switch {
	case q == "SELECT pg_advisory_xact_lock($1)":
		if args[0].Value != migrationLockID {
			return nil, errors.New("wrong transaction lock")
		}
	case q == "test read projection":
		if d.committed != 21 || d.pending != 22 {
			return nil, errors.New("projection outside Installed append")
		}
		d.pendingProjection = true
	case q == "test step":
		d.ddl++
	case strings.HasPrefix(q, "INSERT INTO huetix_m0.schema_migrations"):
		if args[0].Value != int64(d.pending+1) {
			return nil, errors.New("non-sequential step")
		}
		d.pending++
	case strings.HasPrefix(q, "SET LOCAL "), strings.HasPrefix(q, "CREATE SCHEMA "), strings.HasPrefix(q, "GRANT USAGE ON SCHEMA "):
	default:
		return nil, fmt.Errorf("unexpected exec: %s", q)
	}
	return driver.RowsAffected(1), nil
}
func (d *freshTestConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if q == "SELECT pg_catalog.pg_try_advisory_lock($1)" && !d.inTx && args[0].Value == migrationLockID {
		d.locked = d.lockAvailable
		return &freshTestRows{[]driver.Value{d.locked}}, nil
	}
	if !d.inTx {
		return nil, errors.New("unfenced query")
	}
	var row []driver.Value
	switch {
	case q == unsafeRuntimeRole:
		row = []driver.Value{false}
	case strings.HasPrefix(q, "SELECT pg_has_role"):
		row = []driver.Value{false, d.committed != 0}
	case strings.HasPrefix(q, "SELECT EXISTS (SELECT 1 FROM pg_class"):
		row = []driver.Value{false}
	case strings.HasPrefix(q, "SELECT count(*),coalesce(max(version),0)"):
		row = []driver.Value{int64(d.pending), int64(d.pending)}
	case strings.HasPrefix(q, "SELECT name=$2 AND checksum=$3 AND runtime_role=$4"):
		row = []driver.Value{args[0].Value.(int64) <= int64(d.committed)}
	case strings.Contains(q, "pg_catalog.has_schema_privilege"):
		row = []driver.Value{true}
	default:
		return nil, fmt.Errorf("unexpected query: %s", q)
	}
	return &freshTestRows{row}, nil
}

type freshTestRows struct{ values []driver.Value }

func (r *freshTestRows) Columns() []string { return make([]string, len(r.values)) }
func (*freshTestRows) Close() error        { return nil }
func (r *freshTestRows) Next(dest []driver.Value) error {
	if r.values == nil {
		return io.EOF
	}
	copy(dest, r.values)
	r.values = nil
	return nil
}
