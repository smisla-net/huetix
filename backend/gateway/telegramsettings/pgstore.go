package telegramsettings

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
)

var ErrNotFound = errors.New("project Telegram scope not found")

// DBTX accepts a database for reads or the caller's locked owner transaction.
type DBTX interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type savedSettings struct {
	Bot    Bot
	Routes []Route
}

const loadSQL = `
SELECT s.revision,s.document
FROM huetix_m0.projects p LEFT JOIN huetix_notify.project_settings s ON s.project_id=p.id
WHERE p.id=$1`

// Load is an internal read for a previously authorized project or the scoped
// sender. The Snapshot has no token or ciphertext. Use LoadOwned at owner HTTP.
func Load(ctx context.Context, db DBTX, projectID string) (Snapshot, error) {
	return load(projectID, db.QueryRowContext(ctx, loadSQL, projectID))
}

// LoadOwned checks project scope and reads the snapshot in one statement.
func LoadOwned(ctx context.Context, db DBTX, projectID, owner string) (Snapshot, error) {
	if owner == "" {
		return Snapshot{}, ErrNotFound
	}
	return load(projectID, db.QueryRowContext(ctx, loadSQL+` AND p.owner_username=$2`, projectID, owner))
}

func load(projectID string, row *sql.Row) (Snapshot, error) {
	if !projectPattern.MatchString(projectID) {
		return Snapshot{}, ErrNotFound
	}
	var revision sql.NullInt64
	var raw []byte
	if err := row.Scan(&revision, &raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Snapshot{}, ErrNotFound
		}
		return Snapshot{}, err
	}
	if !revision.Valid {
		return New(projectID)
	}
	var d savedSettings
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(raw) > 16384 || dec.Decode(&d) != nil || dec.Decode(new(any)) != io.EOF {
		return Snapshot{}, ErrInvalid
	}
	s := Snapshot{ProjectID: projectID, Revision: revision.Int64, Bot: d.Bot, Routes: d.Routes}
	if s.Revision <= 0 || s.validate() != nil {
		return Snapshot{}, ErrInvalid
	}
	return s, nil
}

// Save is for the caller's previously authorized and locked project write
// transaction. It accepts only a domain-produced next snapshot. The caller
// must roll back on ANY error. No book/payment work belongs in this transaction.
// A new project token is sealed with generation=expected+1; nil means retain
// the same project credential. Switching to global revokes the old credential.
func Save(ctx context.Context, tx *sql.Tx, projectID string, expected int64, next Snapshot, sealed *SealedCredential) error {
	return save(ctx, tx, projectID, "", expected, next, sealed)
}

// SaveOwned rechecks the authenticated owner in the same write transaction.
func SaveOwned(ctx context.Context, tx *sql.Tx, projectID, owner string, expected int64, next Snapshot, sealed *SealedCredential) error {
	if owner == "" {
		return ErrNotFound
	}
	return save(ctx, tx, projectID, owner, expected, next, sealed)
}

func save(ctx context.Context, tx *sql.Tx, projectID, owner string, expected int64, next Snapshot, sealed *SealedCredential) error {
	if tx == nil || next.ProjectID != projectID || next.Revision <= 0 || expected != next.Revision-1 {
		return ErrInvalid
	}
	binds, err := next.ActiveBindings()
	if err != nil {
		return err
	}
	const lock = `SELECT id FROM huetix_m0.projects WHERE id=$1`
	var id string
	if owner != "" {
		err = tx.QueryRowContext(ctx, lock+` AND owner_username=$2 FOR UPDATE`, projectID, owner).Scan(&id)
	} else {
		err = tx.QueryRowContext(ctx, lock+` FOR UPDATE`, projectID).Scan(&id)
	}
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	before, err := Load(ctx, tx, projectID)
	if err != nil {
		return err
	}
	if before.Revision != expected {
		return ErrConflict
	}
	rotated := next.Bot.Mode == Project && (before.Bot != next.Bot)
	if (rotated && (next.Bot.Generation != next.Revision || (sealed == nil || sealed.scope == nil || !sealed.validFor(projectID, next.Bot)))) || (!rotated && sealed != nil) {
		return ErrSecret
	}
	if next.Bot.Mode == Project && !rotated {
		if _, err = LoadProjectCredential(ctx, tx, projectID, next.Bot); err != nil {
			return err
		}
	}
	// Never trust a request for an activation timestamp. Confirm and owner
	// updates share this locked save. Only changed, verified support targets
	// get a fresh watermark. Invoice/payment subscriptions stay independent.
	next.Routes = append([]Route(nil), next.Routes...)
	var since int64
	for i := range next.Routes {
		r := &next.Routes[i]
		r.SupportSince, r.SupportRevision = 0, 0
		if !r.Active || !r.SupportMessage {
			continue
		}
		for _, old := range before.Routes {
			if old.Active && old.SupportMessage && before.Bot == next.Bot && old.ID == r.ID &&
				old.ChatID == r.ChatID && old.ThreadID == r.ThreadID {
				r.SupportRevision, r.SupportSince = old.SupportRevision, old.SupportSince
				break
			}
		}
		if r.SupportSince == 0 || r.SupportRevision == 0 {
			if since == 0 {
				if err := tx.QueryRowContext(ctx, "SELECT (extract(epoch FROM clock_timestamp())*1000000)::bigint").Scan(&since); err != nil {
					return err
				}
			}
			r.SupportSince, r.SupportRevision = since, next.Revision
		}
	}
	raw, err := json.Marshal(savedSettings{next.Bot, next.Routes})
	if err != nil {
		return ErrInvalid
	}
	result, err := tx.ExecContext(ctx, `
INSERT INTO huetix_notify.project_settings(project_id,revision,document) VALUES($1,$2,$3::jsonb)
ON CONFLICT(project_id) DO UPDATE SET revision=EXCLUDED.revision,document=EXCLUDED.document
WHERE huetix_notify.project_settings.revision=$4`, projectID, next.Revision, string(raw), expected)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return ErrConflict
	}
	switch {
	case rotated:
		_, err = tx.ExecContext(ctx, `
INSERT INTO huetix_notify.project_bot_secret(project_id,bot_id,generation,sealed) VALUES($1,$2,$3,$4)
ON CONFLICT (project_id) DO UPDATE SET bot_id=EXCLUDED.bot_id,generation=EXCLUDED.generation,sealed=EXCLUDED.sealed`,
			projectID, next.Bot.ID, next.Bot.Generation, sealed.scope().data)
	case next.Bot.Mode == Global && before.Bot.Mode == Project:
		_, err = tx.ExecContext(ctx, `DELETE FROM huetix_notify.project_bot_secret WHERE project_id=$1`, projectID)
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM huetix_notify.project_bindings WHERE project_id=$1`, projectID); err != nil {
		return err
	}
	for _, b := range binds {
		if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_notify.project_bindings(project_id,event_kind,slot,destination_id,revision)
  VALUES($1,$2,$3,$4,$5)`, b.ProjectID, b.EventKind, b.Slot, b.DestinationID, b.Revision); err != nil {
			return err
		}
	}
	return nil
}

// LoadProjectCredential is internal to scoped resolution. It returns only the
// sealed bytes for the exactly requested current credential (no fallback). The
// last binding still needs checking in the sender before outbound delivery.
func LoadProjectCredential(ctx context.Context, db DBTX, projectID string, bot Bot) ([]byte, error) {
	if !projectPattern.MatchString(projectID) || !bot.valid() || bot.Mode != Project {
		return nil, ErrSecret
	}
	var sealed []byte
	err := db.QueryRowContext(ctx, `
 SELECT b.sealed FROM huetix_notify.project_bot_secret b
 JOIN huetix_notify.project_settings s USING (project_id)
 JOIN huetix_m0.projects p ON p.id=b.project_id
 WHERE b.project_id=$1 AND b.bot_id=$2 AND b.generation=$3
 AND s.document->'Bot'=jsonb_build_object('Mode','project','ID',$2::bigint,'Generation',$3::bigint)
 `, projectID, bot.ID, bot.Generation).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrSecret
	}
	if err != nil {
		return nil, err
	}
	if !validCiphertextSize(sealed) {
		return nil, ErrSecret
	}
	return sealed, nil
}
