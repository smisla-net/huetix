package owner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	_ "github.com/glebarez/go-sqlite"
	"github.com/smisla-net/huetix/backend/gateway/bepusdtimport"
	"github.com/smisla-net/huetix/backend/gateway/importarchive"
)

// Imported facts are append-only and private to the installation owner.
// No payment query, provider, delivery worker or reconciliation job uses them.
const OperationsSchema = `
CREATE TABLE huetix_coss.legacy_history (
 owner_username text NOT NULL,
 id text NOT NULL CHECK(id ~ '^[a-f0-9]{64}$'),
 origin text NOT NULL CHECK(origin ~ '^[a-f0-9]{32}$'),
 project_id text NOT NULL REFERENCES huetix_m0.projects(id),
 fingerprint text NOT NULL CHECK(fingerprint ~ '^[a-f0-9]{64}$'),
 facts jsonb NOT NULL,
 archived_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(owner_username,id));
CREATE INDEX legacy_history_source ON huetix_coss.legacy_history(owner_username,origin,id);
CREATE INDEX legacy_history_recent ON huetix_coss.legacy_history(owner_username,archived_at DESC,id);
CREATE TABLE huetix_coss.legacy_batches (
 owner_username text NOT NULL,
 id text NOT NULL CHECK(id ~ '^[a-f0-9]{64}$'),
 added integer NOT NULL CHECK(added>=0),
 already integer NOT NULL CHECK(already>=0),
 archived_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(owner_username,id));
CREATE INDEX legacy_batches_recent ON huetix_coss.legacy_batches(owner_username,archived_at DESC,id);
GRANT SELECT,INSERT ON huetix_coss.legacy_history,huetix_coss.legacy_batches TO huetix_runtime;
`

const sqliteUploadBytes = 16 << 20

var archiveDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)
var archiveOrigin = regexp.MustCompile(`^[a-f0-9]{32}$`)
var archiveProjectionSlot = make(chan struct{}, 1)

type archiveRequest struct {
	Before     string `json:"before,omitempty"`
	Action     string `json:"action"`
	Origin     string `json:"origin"`
	Projection string `json:"projection"`
	SQLite     string `json:"sqlite"`
	Offset     int    `json:"offset"`
	SingleShop bool   `json:"single_shop"`
	Mappings   []struct {
		Group   string `json:"group"`
		Project string `json:"project"`
	} `json:"mappings"`
	Exceptions []bepusdtimport.InvoiceMapping `json:"exceptions"`
	Review     string                         `json:"review"`
	Selected   []string                       `json:"selected"`
	Batch      string                         `json:"batch"`
}

type archiveBatch struct {
	ID       string    `json:"id"`
	Added    int       `json:"added"`
	Already  int       `json:"already"`
	Archived time.Time `json:"archived"`
}

func digestJSON(data any) string {
	raw, _ := json.Marshal(data)
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func projectSQLiteArchive(ctx context.Context, req archiveRequest) ([]byte, error) {
	if !req.SingleShop || len(req.SQLite) > base64.StdEncoding.EncodedLen(sqliteUploadBytes) {
		return nil, bepusdtimport.ErrSQLiteProjection
	}
	b, err := base64.StdEncoding.Strict().DecodeString(req.SQLite)
	if err != nil || len(b) < 100 || len(b) > sqliteUploadBytes ||
		string(b[:16]) != "SQLite format 3\x00" || b[18] != 1 || b[19] != 1 {
		return nil, bepusdtimport.ErrSQLiteProjection
	}
	// CreateTemp creates a private file. Linux containers expose a writable
	// memory-backed /dev/shm even if their root filesystem is read-only.
	directory := ""
	if runtime.GOOS == "linux" {
		directory = "/dev/shm"
	}
	source, err := os.CreateTemp(directory, "huetix-legacy-*")
	if err != nil {
		return nil, bepusdtimport.ErrSQLiteProjection
	}
	defer os.Remove(source.Name())
	_, writeErr := source.Write(b)
	if closeErr := source.Close(); closeErr != nil || writeErr != nil {
		return nil, bepusdtimport.ErrSQLiteProjection
	}
	location := url.URL{Scheme: "file", Path: source.Name()}
	options := location.Query()
	options.Set("mode", "ro")
	options.Set("immutable", "1")
	for _, option := range []string{"trusted_schema(OFF)", "query_only(ON)", "temp_store(MEMORY)"} {
		options.Add("_pragma", option)
	}
	location.RawQuery = options.Encode()
	db, err := sql.Open("sqlite", location.String())
	if err != nil {
		return nil, bepusdtimport.ErrSQLiteProjection
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	sum := sha256.Sum256(b)
	out, err := bepusdtimport.ProjectResolvedSQLite(ctx, db, bepusdtimport.SQLiteProjectionOptions{
		BackupKind: bepusdtimport.SQLiteBackupKind, BackupSHA256: hex.EncodeToString(sum[:]),
		ClockKind: bepusdtimport.SQLiteClockKind, ClockOffsetMinutes: req.Offset,
		SourceProfile: bepusdtimport.SourceProfile, Origin: req.Origin,
	})
	if err != nil {
		return nil, err
	}
	// Only SQLite snapshots explicitly confirmed as single-shop enter this
	// path. The native projection never guesses shop membership.
	return bytes.ReplaceAll(out, []byte(`"group":"__unassigned__"`), []byte(`"group":"legacy-shop"`)), nil
}

func (s *Service) archive(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	select {
	case archiveProjectionSlot <- struct{}{}:
		defer func() { <-archiveProjectionSlot }()
	default:
		failure(c, http.StatusTooManyRequests, "archive.busy")
		return
	}
	var req archiveRequest
	if !decodeBounded(c, &req, int64(base64.StdEncoding.EncodedLen(sqliteUploadBytes)+(128<<10))) {
		invalid(c)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 12*time.Second)
	defer cancel()
	switch req.Action {
	case "batches", "history", "readback":
		s.readArchive(c, ctx, req)
		return
	case "inspect", "review", "prepare", "commit":
	default:
		invalid(c)
		return
	}
	if !archiveOrigin.MatchString(req.Origin) || len(req.Mappings) > 128 ||
		len(req.Selected) > 128 || len(req.Exceptions) > 1000 || (req.SQLite == "") == (req.Projection == "") {
		invalid(c)
		return
	}
	data := []byte(req.Projection)
	if req.SQLite != "" {
		var err error
		data, err = projectSQLiteArchive(ctx, req)
		if err != nil {
			invalid(c)
			return
		}
	}
	review, err := importarchive.OpenOperatorReview(bytes.NewReader(data), req.Origin)
	if err != nil {
		invalid(c)
		return
	}
	mappings := make([]bepusdtimport.Mapping, 0, len(req.Mappings))
	for _, in := range req.Mappings {
		mappings = append(mappings, bepusdtimport.Mapping{Group: in.Group, ProjectID: in.Project})
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: req.Action != "commit"})
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	owner := s.config.Username
	selected := make(map[string]bool, len(req.Selected))
	for _, id := range req.Selected {
		if !archiveDigest.MatchString(id) || selected[id] {
			invalid(c)
			return
		}
		selected[id] = true
	}
	if req.Action == "commit" || req.Action == "prepare" {
		if len(selected) == 0 || !archiveDigest.MatchString(req.Review) {
			invalid(c)
			return
		}
		slices.Sort(req.Selected)
	}
	if req.Action == "commit" {
		// Serialize archive commits. Project locks below also serialize the
		// collision check with native invoice creation for mapped projects.
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(134117409)`); err != nil {
			unavailable(c)
			return
		}
	}
	projects, target, err := archiveInventory(ctx, tx, owner, req.Origin, mappings, req.Exceptions, data, req.Action == "commit")
	if errors.Is(err, bepusdtimport.ErrInvalid) {
		invalid(c)
		return
	}
	if err != nil {
		unavailable(c)
		return
	}
	view, err := review.ViewInvoiceMappings(mappings, req.Exceptions, target)
	if err != nil {
		invalid(c)
		return
	}
	if req.Action == "inspect" || req.Action == "review" {
		if tx.Commit() != nil {
			unavailable(c)
			return
		}
		if s.installationOwner(c) {
			success(c, 200, gin.H{"projects": projects, "preview": view})
		}
		return
	}
	var identity = []any{view.ProjectionSHA256, req.Review, mappings, req.Selected}
	if len(req.Exceptions) > 0 {
		slices.SortFunc(req.Exceptions, func(a, b bepusdtimport.InvoiceMapping) int { return strings.Compare(a.ID, b.ID) })
		identity = append(identity, req.Exceptions)
	}
	batchID := digestJSON(identity)
	prior, err := readArchiveBatch(ctx, tx, owner, batchID)
	if err == nil {
		if req.Action == "prepare" {
			if tx.Commit() != nil {
				unavailable(c)
				return
			}
			if s.installationOwner(c) {
				success(c, http.StatusOK, gin.H{"id": prior.ID})
			}
		} else if s.commitSetupWrite(c, tx) {
			success(c, 200, prior)
		}
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		unavailable(c)
		return
	}
	if view.ReviewSHA256 != req.Review {
		failure(c, http.StatusConflict, "archive.review_changed")
		return
	}
	var pending []bepusdtimport.HistoryItem
	already := 0
	for _, item := range view.History.History {
		if !selected[item.ID] {
			continue
		}
		switch item.Decision {
		case bepusdtimport.AlreadyRecorded:
			already++
		case bepusdtimport.ProposeHistory:
			pending = append(pending, item)
		default:
			failure(c, http.StatusConflict, "archive.review_changed")
			return
		}
	}
	added := len(pending)
	if added+already != len(selected) {
		failure(c, http.StatusConflict, "archive.review_changed")
		return
	}
	if req.Action == "prepare" {
		if tx.Commit() != nil {
			unavailable(c)
			return
		}
		if s.installationOwner(c) {
			success(c, http.StatusOK, gin.H{"id": batchID})
		}
		return
	}
	for _, item := range pending {
		facts, _ := json.Marshal(struct {
			bepusdtimport.HistoryItem
			Batch string `json:"archive_batch_id"`
		}{HistoryItem: item, Batch: batchID})
		_, err = tx.ExecContext(ctx, `INSERT INTO huetix_coss.legacy_history
   (owner_username,id,origin,project_id,fingerprint,facts) VALUES($1,$2,$3,$4,$5,$6::jsonb)`,
			owner, item.ID, req.Origin, item.ProjectID, item.Fingerprint, string(facts))
		if err != nil {
			unavailable(c)
			return
		}
	}
	result := archiveBatch{ID: batchID, Added: added, Already: already}
	err = tx.QueryRowContext(ctx, `INSERT INTO huetix_coss.legacy_batches(owner_username,id,added,already)
 VALUES($1,$2,$3,$4) RETURNING archived_at`, owner, batchID, added, already).Scan(&result.Archived)
	if err != nil {
		unavailable(c)
		return
	}
	if s.commitSetupWrite(c, tx) {
		success(c, 200, result)
	}
}

func archiveInventory(ctx context.Context, tx *sql.Tx, owner, origin string, mappings []bepusdtimport.Mapping, exceptions []bepusdtimport.InvoiceMapping, data []byte, write bool) ([]projectData, bepusdtimport.Target, error) {
	projects := []projectData{}
	target := bepusdtimport.Target{Projects: []string{}, History: []bepusdtimport.PriorHistory{}, LiveReferences: []bepusdtimport.TargetReference{}}
	rows, err := tx.QueryContext(ctx, `SELECT id,name FROM huetix_m0.projects WHERE owner_username=$1 ORDER BY name,id LIMIT 1001`, owner)
	if err != nil {
		return nil, target, err
	}
	for rows.Next() {
		var p projectData
		if err := rows.Scan(&p.ID, &p.Name); err != nil {
			rows.Close()
			return nil, target, err
		}
		projects = append(projects, p)
		target.Projects = append(target.Projects, p.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, target, err
	}
	if len(projects) > 1000 {
		return nil, target, bepusdtimport.ErrInvalidArchive
	}
	snap, _, err := bepusdtimport.DecodeArchive(bytes.NewReader(data))
	if err != nil {
		return nil, target, err
	}
	destination, err := bepusdtimport.InvoiceDestination(snap, mappings, exceptions, target.Projects)
	if err != nil {
		return nil, target, err
	}
	pins := make([]string, 0, len(mappings)+len(exceptions))
	for _, mapping := range mappings {
		pins = append(pins, mapping.ProjectID)
	}
	for _, exception := range exceptions {
		if exception.ProjectID != "" {
			pins = append(pins, exception.ProjectID)
		}
	}
	if write {
		slices.Sort(pins)
		for _, pin := range slices.Compact(pins) {
			var verified string
			if err := tx.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 AND owner_username=$2 FOR UPDATE`, pin, owner).Scan(&verified); err != nil {
				return nil, target, err
			}
		}
	}
	type reference struct {
		Project  string `json:"project"`
		External string `json:"external"`
	}
	refs := []reference{}
	for _, row := range snap.Orders {
		if project := destination(row); project != "" && row.ExternalID != "" {
			refs = append(refs, reference{Project: project, External: row.ExternalID})
		}
	}
	if len(refs) > 0 {
		raw, _ := json.Marshal(refs)
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT i.project_id,i.external_order_id
 FROM jsonb_to_recordset($1::jsonb) AS r(project text,external text)
 JOIN huetix_utxo.identities i ON (i.project_id,i.external_order_id)=(r.project,r.external)`, string(raw))
		if err != nil {
			return nil, target, err
		}
		for rows.Next() {
			var ref bepusdtimport.TargetReference
			if err := rows.Scan(&ref.ProjectID, &ref.ExternalID); err != nil {
				rows.Close()
				return nil, target, err
			}
			target.LiveReferences = append(target.LiveReferences, ref)
		}
		if err := rows.Err(); err != nil {
			return nil, target, err
		}
	}
	rows, err = tx.QueryContext(ctx, `SELECT id,fingerprint,project_id FROM huetix_coss.legacy_history
 WHERE owner_username=$1 AND origin=$2 ORDER BY id LIMIT 10001`, owner, origin)
	if err != nil {
		return nil, target, err
	}
	defer rows.Close()
	for rows.Next() {
		var prior bepusdtimport.PriorHistory
		if err := rows.Scan(&prior.ID, &prior.Fingerprint, &prior.ProjectID); err != nil {
			return nil, target, err
		}
		target.History = append(target.History, prior)
	}
	if len(target.History) > 10000 {
		return nil, target, bepusdtimport.ErrInvalidArchive
	}
	return projects, target, rows.Err()
}

func readArchiveBatch(ctx context.Context, tx *sql.Tx, owner, id string) (archiveBatch, error) {
	var b archiveBatch
	err := tx.QueryRowContext(ctx, `SELECT id,added,already,archived_at FROM huetix_coss.legacy_batches
 WHERE owner_username=$1 AND id=$2`, owner, id).Scan(&b.ID, &b.Added, &b.Already, &b.Archived)
	return b, err
}

func (s *Service) readArchive(c *gin.Context, ctx context.Context, req archiveRequest) {
	var result gin.H
	if req.Before != "" && (!archiveDigest.MatchString(req.Before) || !oneOf(req.Action, "batches", "history")) {
		invalid(c)
		return
	}
	switch req.Action {
	case "batches":
		rows, err := s.db.QueryContext(ctx, `SELECT id,added,already,archived_at FROM huetix_coss.legacy_batches
 WHERE owner_username=$1 AND ($2='' OR (archived_at,id)<(SELECT archived_at,id FROM huetix_coss.legacy_batches WHERE owner_username=$1 AND id=$2))
 ORDER BY archived_at DESC,id DESC LIMIT 101`, s.config.Username, req.Before)
		if err != nil {
			unavailable(c)
			return
		}
		defer rows.Close()
		batches := []archiveBatch{}
		for rows.Next() {
			var b archiveBatch
			if rows.Scan(&b.ID, &b.Added, &b.Already, &b.Archived) != nil {
				unavailable(c)
				return
			}
			batches = append(batches, b)
		}
		if rows.Err() != nil {
			unavailable(c)
			return
		}
		rows.Close()
		var next string
		if len(batches) > 100 {
			next = batches[99].ID
			batches = batches[:100]
		}
		result = gin.H{"batches": batches, "next": next}
	case "history":
		rows, err := s.db.QueryContext(ctx, `SELECT h.facts,p.name,h.id FROM huetix_coss.legacy_history h
 JOIN huetix_m0.projects p ON p.id=h.project_id AND p.owner_username=h.owner_username
 WHERE h.owner_username=$1 AND ($2='' OR (h.archived_at,h.id)<(SELECT archived_at,id FROM huetix_coss.legacy_history WHERE owner_username=$1 AND id=$2))
 ORDER BY h.archived_at DESC,h.id DESC LIMIT 501`, s.config.Username, req.Before)
		if err != nil {
			unavailable(c)
			return
		}
		defer rows.Close()
		type line struct {
			Facts json.RawMessage `json:"facts"`
			Name  string          `json:"project"`
		}
		history := []line{}
		var last, next string
		for rows.Next() {
			var row line
			if len(history) == 500 {
				next = last
				break
			}
			if rows.Scan(&row.Facts, &row.Name, &last) != nil {
				unavailable(c)
				return
			}
			history = append(history, row)
		}
		if rows.Err() != nil {
			unavailable(c)
			return
		}
		rows.Close()
		result = gin.H{"history": history, "next": next}
	default:
		if !archiveDigest.MatchString(req.Batch) {
			invalid(c)
			return
		}
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			unavailable(c)
			return
		}
		defer tx.Rollback()
		b, err := readArchiveBatch(ctx, tx, s.config.Username, req.Batch)
		if errors.Is(err, sql.ErrNoRows) {
			missing(c)
			return
		}
		if err != nil || tx.Commit() != nil {
			unavailable(c)
			return
		}
		result = gin.H{"batch": b}
	}
	if s.installationOwner(c) {
		success(c, 200, result)
	}
}
