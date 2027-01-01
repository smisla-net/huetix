package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"github.com/smisla-net/huetix/backend/runtimecfg"
)

const (
	bscProjectWindowDuration = 120 * time.Second
	bscProjectWindowBudget   = 900 * time.Millisecond
	bscProjectWindowLog      = "huetix_bsc_project_window"
)

var (
	bscProjectWindowID       = regexp.MustCompile(`^prj_[0-9a-f]{32}$`)
	bscProjectWindowRun      = regexp.MustCompile(`^[0-9a-f]{32}$`)
	bscProjectWindowRevision = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

type BSCProjectWindow struct {
	start, close time.Time
	projects     [2]string
	run          string
}

// ParseBSCProjectWindow accepts one fixed scope and a future opening. A
// replacement process cannot start a window after its opening has passed.
func ParseBSCProjectWindow(raw string, now time.Time) (*BSCProjectWindow, error) {
	if raw == "" {
		return nil, nil
	}
	var cfg struct {
		Start int64  `json:"start"`
		Run   string `json:"run"`
		A     string `json:"A"`
		B     string `json:"B"`
	}
	if len(raw) > 512 || json.Unmarshal([]byte(raw), &cfg) != nil ||
		!bscProjectWindowRun.MatchString(cfg.Run) || cfg.Run == "00000000000000000000000000000000" ||
		!bscProjectWindowID.MatchString(cfg.A) || !bscProjectWindowID.MatchString(cfg.B) || cfg.A == cfg.B {
		return nil, errors.New("invalid BSC project observation")
	}
	start := time.Unix(cfg.Start, 0)
	if !start.After(now) || start.Sub(now) > 10*time.Minute {
		return nil, errors.New("BSC project observation opening is outside startup window")
	}
	return &BSCProjectWindow{start: start, close: start.Add(bscProjectWindowDuration), projects: [2]string{cfg.A, cfg.B}, run: cfg.Run}, nil
}

type bscProjectWindowBinding struct {
	address, projectVersion, recipientVersion, fingerprint string
	cursor, gaps, cursorIncidents, scanIncidents           int64
}

type bscProjectWindowSample struct {
	status   scanner.Status
	bindings [2]bscProjectWindowBinding
	known    bool
	ready    [2]*bool
}

type bscProjectWindowObserver struct {
	db        *sql.DB
	status    func() scanner.Status
	qualified func(scanner.Status) bool
	ready     func(context.Context, string) (bool, error)
}

func (w *Workers) bscProjectWindowObserver() bscProjectWindowObserver {
	o := bscProjectWindowObserver{db: w.db, ready: w.Payments().Ready}
	if w.scanner != nil {
		o.status = w.scanner.Status
		o.qualified = w.scanner.RecipientReadSourceReady
	}
	return o
}

// RunBSCProjectWindow observes only the two time boundaries of one startup
// window. The caller cancels and joins this function during normal shutdown.
func (w *Workers) RunBSCProjectWindow(ctx context.Context, window *BSCProjectWindow, sink io.Writer) {
	w.bscProjectWindowObserver().run(ctx, window, runtimecfg.BuildID(), sink)
}

func (o bscProjectWindowObserver) run(ctx context.Context, window *BSCProjectWindow, revision string, sink io.Writer) {
	scheduleOrigin := time.Now()
	if window == nil || !bscProjectWindowRevision.MatchString(revision) || !window.start.After(scheduleOrigin) {
		return
	}
	var opening bscProjectWindowSample
	var seed [32]byte
	rand.Read(seed[:])
	openingDue := scheduleOrigin.Add(window.start.Sub(scheduleOrigin))
	for i, slot := range [2]time.Time{window.start, window.close} {
		due := openingDue.Add(slot.Sub(window.start))
		timer := time.NewTimer(time.Until(due))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		sample := o.collectAtBoundary(ctx, window.projects, slot)
		if ctx.Err() != nil {
			return
		}
		phase := "opening"
		if i == 0 {
			opening = sample
		} else {
			phase = "closing"
			sample.bindTo(opening)
		}
		if !sample.write(sink, bscProjectWindowBoundary{
			run: window.run, revision: revision, phase: phase, start: window.start.Unix(), at: slot.Unix(),
			offset: time.Since(openingDue).Milliseconds(), seed: seed,
		}) {
			return
		}
	}
}

// Use a monotonic read budget and also reject wall-clock movement outside
// the labelled UTC slot. A consumer independently checks the Docker timestamp.
func (o bscProjectWindowObserver) collectAtBoundary(ctx context.Context, ids [2]string, slot time.Time) bscProjectWindowSample {
	now, until := time.Now(), slot.Add(bscProjectWindowBudget)
	if now.Before(slot) || !now.Before(until) {
		return bscProjectWindowSample{}
	}
	readCtx, cancel := context.WithTimeout(ctx, until.Sub(now))
	defer cancel()
	sample := o.collect(readCtx, ids)
	finished := time.Now()
	if readCtx.Err() != nil || finished.Before(slot) || !finished.Before(until) {
		return bscProjectWindowSample{}
	}
	return sample
}

func (o bscProjectWindowObserver) collect(ctx context.Context, ids [2]string) bscProjectWindowSample {
	if o.status == nil || ctx.Err() != nil {
		return bscProjectWindowSample{}
	}
	before := o.status()
	if before.ActiveSource != "primary" || before.Finalized == 0 || !o.qualified(before) {
		return bscProjectWindowSample{}
	}
	bindings, err := readBSCProjectWindowBindings(ctx, o.db, ids)
	if err != nil {
		return bscProjectWindowSample{}
	}
	var ready [2]*bool
	for i, binding := range bindings {
		if binding.address != "" && binding.recipientVersion != "" && binding.fingerprint != "" {
			result, err := o.ready(ctx, binding.address)
			if err == nil {
				ready[i] = &result
			}
		}
		if o.status() != before || !o.qualified(before) || ctx.Err() != nil {
			return bscProjectWindowSample{}
		}
	}
	after, err := readBSCProjectWindowBindings(ctx, o.db, ids)
	if err != nil || o.status() != before || !o.qualified(before) || ctx.Err() != nil {
		return bscProjectWindowSample{}
	}
	for i := range bindings {
		if bindings[i] != after[i] {
			ready[i] = nil
		}
	}
	return bscProjectWindowSample{status: before, bindings: after, known: true, ready: ready}
}

// The recipient and incident caps bound historical work independently of
// the statement deadline. Over-cap scopes cannot report a payment decision.
const bscProjectWindowSnapshotSQL = `
WITH scope AS MATERIALIZED (
  SELECT address FROM huetix_m0.recipients WHERE project_id=$1 ORDER BY address LIMIT 65
), counts AS (
  SELECT count(*) FILTER (WHERE ac.last_error IS NOT NULL OR ac.gap_from IS NOT NULL OR ac.gap_to IS NOT NULL) AS gaps,
         count(*) FILTER (WHERE ac.incident) AS cursor_incidents
  FROM scope JOIN huetix_m0.scan_cursors ac ON ac.recipient=scope.address
), incidents AS (
  SELECT count(*) AS total FROM (
    SELECT 1 FROM scope JOIN huetix_m0.scan_incidents i ON i.recipient=scope.address LIMIT 257
  ) limited
)
SELECT COALESCE(p.current_address,''),p.xmin::text,COALESCE(r.xmin::text,''),
       CASE WHEN (SELECT count(*) FROM scope)<65 AND incidents.total<257
         THEN encode(sha256(convert_to(jsonb_build_array(
           p.id,p.current_address,p.xmin::text,r.xmin::text,c.xmin::text,c.height,c.checked,
           counts.gaps,counts.cursor_incidents,incidents.total
         )::text,'UTF8')),'hex')
         ELSE '' END,
       COALESCE(c.height,0),counts.gaps,counts.cursor_incidents,incidents.total
FROM huetix_m0.projects p
LEFT JOIN huetix_m0.recipients r ON r.address=p.current_address AND r.project_id=p.id
LEFT JOIN huetix_m0.scan_cursors c ON c.recipient=r.address
CROSS JOIN counts CROSS JOIN incidents
WHERE p.id=$1`

func readBSCProjectWindowBindings(ctx context.Context, db *sql.DB, ids [2]string) ([2]bscProjectWindowBinding, error) {
	var bindings [2]bscProjectWindowBinding
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return bindings, err
	}
	defer tx.Rollback()
	for i, id := range ids {
		b := &bindings[i]
		err := tx.QueryRowContext(ctx, bscProjectWindowSnapshotSQL, id).
			Scan(&b.address, &b.projectVersion, &b.recipientVersion, &b.fingerprint,
				&b.cursor, &b.gaps, &b.cursorIncidents, &b.scanIncidents)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return bindings, err
		}
	}
	return bindings, nil
}

func (s *bscProjectWindowSample) bindTo(opening bscProjectWindowSample) {
	if !s.known || !opening.known || s.status.ActiveSource != opening.status.ActiveSource ||
		s.status.SourceGeneration != opening.status.SourceGeneration {
		s.ready = [2]*bool{}
		return
	}
	for i, old := range opening.bindings {
		newBinding := s.bindings[i]
		if newBinding.address != old.address || newBinding.projectVersion != old.projectVersion ||
			newBinding.recipientVersion != old.recipientVersion {
			s.ready[i] = nil
		}
	}
}

type bscProjectWindowBoundary struct {
	run, revision, phase string
	start, at, offset    int64
	seed                 [32]byte
}

func (s bscProjectWindowSample) write(sink io.Writer, boundary bscProjectWindowBoundary) bool {
	var source *string
	if s.known && s.status.ActiveSource != "" && s.status.ActiveSource != "none" {
		sum := sha256.Sum256(fmt.Appendf(nil, "%x:%s:%s:%d", boundary.seed, boundary.run, s.status.ActiveSource, s.status.SourceGeneration))
		stamp := fmt.Sprintf("%x", sum)
		source = &stamp
	}
	ready := make(map[string]*bool, 2)
	match := make(map[string]*string, 2)
	for i, alias := range [2]string{"A", "B"} {
		ready[alias], match[alias] = nil, nil
		b := s.bindings[i]
		if source != nil && s.ready[i] != nil && b.fingerprint != "" {
			input := fmt.Appendf(nil, "%s:%s:%s:%d:%d:%s:%d:%s:%s:%d:%d:%d:%d:%t",
				boundary.run, boundary.revision, boundary.phase, boundary.start, boundary.at, *source,
				s.status.Finalized, alias, b.fingerprint, b.cursor, b.gaps, b.cursorIncidents, b.scanIncidents, *s.ready[i])
			proof := fmt.Sprintf("%x", sha256.Sum256(input))
			ready[alias], match[alias] = s.ready[i], &proof
		}
	}
	record := struct {
		Run      string             `json:"run"`
		Revision string             `json:"revision"`
		Phase    string             `json:"phase"`
		Start    int64              `json:"start"`
		At       int64              `json:"at"`
		Offset   int64              `json:"offsetMs"`
		Rail     string             `json:"rail"`
		Source   *string            `json:"source"`
		Ready    map[string]*bool   `json:"ready"`
		Match    map[string]*string `json:"match"`
	}{boundary.run, boundary.revision, boundary.phase, boundary.start, boundary.at, boundary.offset,
		"usdt.bep20", source, ready, match}
	wire, _ := json.Marshal(record)
	line := append(append([]byte(bscProjectWindowLog+" "), wire...), '\n')
	n, err := sink.Write(line)
	return err == nil && n == len(line)
}
