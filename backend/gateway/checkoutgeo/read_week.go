package checkoutgeo

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"time"
)

var ErrStore = errors.New("checkout geography storage unavailable")

type countryCellV1 struct {
	Country  CountryCode `json:"country"`
	Eligible int64       `json:"eligible"`
	Booked   int64       `json:"booked"`
}

// ClosedReader holds only a commissioned read-only database pool and the
// immutable catalogue used to validate published rows. It cannot issue a
// permit, run a capture or publisher, or see raw checkout observations.
type ClosedReader struct {
	verifier *Verifier
	project  string
	db       *sql.DB
}

// NewClosedReader admits the exact read_week capability on a dedicated
// database login. A valid commissioned reader may have no published rows;
// this constructor never infers or enables capture. The pool remains owned
// by the caller and should not share the ordinary owner/finance DB role.
func NewClosedReader(parent context.Context, v *Verifier, project string, db *sql.DB) (*ClosedReader, error) {
	if v == nil || v.installation == [16]byte{} || len(v.countries) == 0 || !validProjectID(project) || db == nil {
		return nil, ErrConfiguration
	}
	ctx, cancel := context.WithTimeout(noRequestContext{parent}, writeBudget)
	defer cancel()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true})
	if err != nil {
		return nil, ErrStore
	}
	defer tx.Rollback()
	if !qualifyReadWeek(ctx, tx) {
		return nil, ErrStore
	}
	return &ClosedReader{verifier: v, project: project, db: db}, nil
}

// MatchesScope validates explicit owner-route selection without looking up
// projects, discovering authority, reading a row or changing policy.
func (p *ClosedReader) MatchesScope(installation [16]byte, project string) bool {
	return p != nil && p.db != nil && p.verifier != nil &&
		installation == p.verifier.installation && project == p.project
}

// The fixed catalog proof runs in the same read-only transaction and
// connection as each read. Nothing inspects stored observations or changes
// grants. If the role, pinned function or privileges differ, do not query it.
const readWeekRoleSQL = `SELECT COALESCE((
 SELECT current_user=session_user AND session_user='huetix_checkout_geo_read'
    AND pg_catalog.current_setting('transaction_read_only')='on'
    AND r.rolcanlogin AND NOT (r.rolsuper OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication OR r.rolbypassrls)
    AND NOT EXISTS(SELECT FROM pg_catalog.pg_auth_members m WHERE m.member=r.oid)
    AND NOT pg_catalog.has_database_privilege(r.oid,pg_catalog.current_database(),'CREATE')
    AND n.nspname='huetix_checkout_geo_v1'
    AND pg_catalog.pg_get_userbyid(n.nspowner)='huetix_checkout_geo_owner'
    AND pg_catalog.pg_get_userbyid(f.proowner)='huetix_checkout_geo_owner'
    AND f.prosecdef AND f.provolatile='s'
    AND f.proconfig=ARRAY['search_path=pg_catalog, pg_temp']::text[]
    AND pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(f.prosrc,'UTF8')),'hex')=
        '0b62497a73ca81bbfc7da42c56638a099fe5efbcaf45c8407d6e3c2fcf09b6b2'
    AND pg_catalog.has_schema_privilege(r.oid,n.oid,'USAGE')
    AND NOT pg_catalog.has_schema_privilege(r.oid,n.oid,'CREATE')
    AND pg_catalog.has_function_privilege(r.oid,f.oid,'EXECUTE')
    AND NOT EXISTS(SELECT FROM pg_catalog.pg_proc x WHERE x.pronamespace=n.oid AND x.oid<>f.oid
                   AND pg_catalog.has_function_privilege(r.oid,x.oid,'EXECUTE'))
    AND NOT EXISTS(SELECT FROM pg_catalog.pg_class x WHERE x.relnamespace=n.oid AND x.relkind IN ('r','p','v','m','f')
                   AND (pg_catalog.has_table_privilege(r.oid,x.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER,MAINTAIN')
                     OR pg_catalog.has_any_column_privilege(r.oid,x.oid,'SELECT,INSERT,UPDATE,REFERENCES')))
    AND NOT EXISTS(SELECT FROM pg_catalog.pg_namespace x
                   WHERE x.nspname IN ('huetix_m0','huetix_checkout_first_v1','huetix_checkout_policy_v1')
                   AND pg_catalog.has_schema_privilege(r.oid,x.oid,'USAGE,CREATE'))
 FROM pg_catalog.pg_roles r
 JOIN pg_catalog.pg_proc f ON f.oid=pg_catalog.to_regprocedure('huetix_checkout_geo_v1.read_week(bytea,text,date,text)')
 JOIN pg_catalog.pg_namespace n ON n.oid=f.pronamespace
 WHERE r.rolname=session_user
),false)`

func qualifyReadWeek(ctx context.Context, tx *sql.Tx) bool {
	var allowed bool
	return tx.QueryRowContext(ctx, readWeekRoleSQL).Scan(&allowed) == nil && allowed && ctx.Err() == nil
}

// ReadClosed returns only the saved, originally composed outcome for this
// exact scope/key. It has no access to per-checkout country or the ledger.
func (p *ClosedReader) ReadClosed(parent context.Context, key CohortKey) (Publication, bool, error) {
	var zero Publication
	if !p.MatchesScope(key.Installation, key.ProjectID) || !validAsset(key.Asset) ||
		!canonicalWeek(key.WeekUTC) || parent.Err() != nil {
		return zero, false, nil
	}
	ctx, cancel := context.WithTimeout(noRequestContext{parent}, writeBudget)
	defer cancel()
	tx, err := p.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true})
	if err != nil {
		return zero, false, ErrStore
	}
	defer tx.Rollback()
	if !qualifyReadWeek(ctx, tx) {
		return zero, false, ErrStore
	}
	var out Publication
	var raw []byte
	var cov, proof, source, catalogue int64
	out.Key = key
	err = tx.QueryRowContext(ctx, `SELECT * FROM huetix_checkout_geo_v1.read_week($1,$2,$3::date,$4)`,
		key.Installation[:], key.ProjectID, key.WeekUTC.Format(time.DateOnly), key.Asset).Scan(
		&out.Cutoff, &out.SnapshotAt, &out.State, &raw, &cov, &proof, &source, &catalogue)
	if errors.Is(err, sql.ErrNoRows) {
		return zero, false, nil
	}
	cutoff := key.WeekUTC.Add(weekLength + bookingGrace)
	if err != nil || ctx.Err() != nil || cov < 0 || proof <= 0 || source <= 0 || catalogue <= 0 ||
		!out.Cutoff.Equal(cutoff) || out.SnapshotAt.Before(cutoff) || !out.SnapshotAt.Before(key.WeekUTC.Add(sourceRetention)) {
		return zero, false, ErrStore
	}
	out.CoverageRevision, out.EvidenceRevision, out.SourceRevision, out.CatalogueRevision = uint64(cov), uint64(proof), uint64(source), uint64(catalogue)
	// A change of the qualified catalogue/source cannot reinterpret old cells.
	if out.SourceRevision != p.verifier.sourceRevision || out.CatalogueRevision != p.verifier.catalogueRevision {
		return zero, false, nil
	}
	switch out.State {
	case NotPublished:
		if !bytes.Equal(raw, []byte("null")) {
			return zero, false, ErrStore
		}
	case Published:
		if cov == 0 || len(raw) == 0 || len(raw) > 32768 {
			return zero, false, ErrStore
		}
		var cells []countryCellV1
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if err := d.Decode(&cells); err != nil || cells == nil || len(cells) > len(p.verifier.countries)+1 ||
			d.Decode(new(any)) != io.EOF {
			return zero, false, ErrStore
		}
		out.Cells = make([]CountryCell, 0, len(cells))
		for _, c := range cells {
			counts := Counts{c.Eligible, c.Booked}
			_, known := p.verifier.countries[c.Country]
			if (!known && c.Country != UnknownCountry) || !validCounts(counts) || !aboveFloor(counts) ||
				(len(out.Cells) != 0 && out.Cells[len(out.Cells)-1].Country >= c.Country) {
				return zero, false, ErrStore
			}
			out.Cells = append(out.Cells, CountryCell{c.Country, counts})
		}
	default:
		return zero, false, ErrStore
	}
	out.Cutoff, out.SnapshotAt = out.Cutoff.UTC(), out.SnapshotAt.UTC()
	return out, true, nil
}

func canonicalWeek(t time.Time) bool {
	return validTime(t) && t.Location() == time.UTC && t.Weekday() == time.Monday &&
		t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 && t.Nanosecond() == 0
}
