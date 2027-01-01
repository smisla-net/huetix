package tonworker

// PostgreSQL is one disposable fixture implementation, not an application
// storage or schema choice. Tests mount the real private opt-in seam.

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

type FixtureTONSharedRetry struct {
	DB    *sql.DB
	Scope string // a deliberately assigned budget, not a source or key hash

	ReadFails, WriteFails, LoseWriteAck bool
	Reads, Writes                       int
	ReturningErr                        error
	BeforeExtend                        func(context.Context) error // fixture fault after source admission
}

var FixtureSharedRetryReadUnknown = errSharedRetryReadUnknown
var FixtureSharedRetryWriteUnknown = errSharedRetryWriteUnknown
var FixtureInvalidRetryMicroseconds = errors.New("fixture retry duration outside raw microsecond bounds")

func fixtureRetryDuration(micros int64) (time.Duration, error) {
	// A PostgreSQL bigint can represent many durations that overflow Go's
	// nanoseconds. Validate the raw number before multiplying, on both paths.
	if micros < 0 || micros > maxSharedRetryDelay.Microseconds() {
		return 0, FixtureInvalidRetryMicroseconds
	}
	return time.Duration(micros) * time.Microsecond, nil
}

// Feed an actual signed bigint at the decoder boundary. The real deadline SQL
// clamps expired rows to zero, so it would not otherwise produce a negative.
func FixtureProbeRetryMicroseconds(ctx context.Context, db *sql.DB, value int64) (int64, time.Duration, error) {
	var raw int64
	if err := db.QueryRowContext(ctx, `SELECT $1::bigint`, value).Scan(&raw); err != nil {
		return 0, 0, err
	}
	left, err := fixtureRetryDuration(raw)
	return raw, left, err
}

func NewFixtureTONSharedRetryWorker(db *sql.DB, src Source, f *FixtureTONSharedRetry) (*Worker, error) {
	raw, err := hex.DecodeString(strings.ReplaceAll(f.Scope, "-", ""))
	if err != nil || len(raw) != 16 {
		return nil, errors.New("invalid fixture scope")
	}
	return newWithSharedRetry(db, src, sharedRetryBudget(raw), f)
}

func FixtureTONDiscoveryStep(ctx context.Context, w *Worker) error {
	return w.discoverStep(ctx)
}

func fixtureRetryScope(b sharedRetryBudget) string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func (f *FixtureTONSharedRetry) LoadRemaining(ctx context.Context, budget sharedRetryBudget) (time.Duration, error) {
	f.Reads++
	if f.ReadFails || f.Scope != fixtureRetryScope(budget) {
		return 0, errors.New("fixture cannot read the scope")
	}
	left, _, err := f.Remaining(ctx)
	return left, err
}

func (f *FixtureTONSharedRetry) ExtendRemaining(ctx context.Context, budget sharedRetryBudget, remaining time.Duration) (time.Duration, error) {
	f.Writes++
	if f.WriteFails || f.Scope != fixtureRetryScope(budget) {
		return 0, errors.New("fixture did not persist the deadline")
	}
	if f.BeforeExtend != nil {
		if err := f.BeforeExtend(ctx); err != nil {
			return 0, err
		}
	}
	_, left, err := f.extend(ctx, remaining)
	f.ReturningErr = err
	if err == nil && f.LoseWriteAck {
		return 0, errors.New("fixture lost the acknowledgment after the committed write")
	}
	return left, err
}

func (f *FixtureTONSharedRetry) Extend(ctx context.Context, remaining time.Duration) (time.Time, error) {
	when, _, err := f.extend(ctx, remaining)
	return when, err
}

func (f *FixtureTONSharedRetry) extend(ctx context.Context, remaining time.Duration) (time.Time, time.Duration, error) {
	if remaining <= 0 || remaining > 24*time.Hour {
		return time.Time{}, 0, fmt.Errorf("invalid fixture retry duration")
	}
	var stored time.Time
	var micros int64
	us := int64((remaining + time.Microsecond - 1) / time.Microsecond)
	err := f.DB.QueryRowContext(ctx, `INSERT INTO huetix_m0.ton_fixture_shared_retry AS h(scope_id,not_before)
		VALUES($1::uuid,clock_timestamp()+$2::bigint*interval '1 microsecond')
		ON CONFLICT(scope_id) DO UPDATE SET not_before=greatest(h.not_before,EXCLUDED.not_before)
		RETURNING not_before,greatest(0,ceil(extract(epoch FROM (not_before-clock_timestamp()))*1000000))::bigint`, f.Scope, us).Scan(&stored, &micros)
	if err != nil {
		return time.Time{}, 0, err
	}
	left, err := fixtureRetryDuration(micros)
	return stored, left, err
}

func (f *FixtureTONSharedRetry) Remaining(ctx context.Context) (time.Duration, bool, error) {
	var micros int64
	err := f.DB.QueryRowContext(ctx, `SELECT greatest(0,ceil(extract(epoch FROM (not_before-clock_timestamp()))*1000000))::bigint
		FROM huetix_m0.ton_fixture_shared_retry WHERE scope_id=$1::uuid`, f.Scope).Scan(&micros)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	left, err := fixtureRetryDuration(micros)
	return left, true, err
}
