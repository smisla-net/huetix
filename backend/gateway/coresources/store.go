// Package coresources manages the private Core RPC pairs used by Workspace UTXO rails.
package coresources

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bscrpc"
	"github.com/smisla-net/huetix/backend/gateway/btcsource"
	"github.com/smisla-net/huetix/backend/gateway/ltcsource"
	"github.com/smisla-net/huetix/backend/gateway/networksettings"
)

const scope = "@coss-core-sources/v1"
const maxRevision = 9007199254740991

type Endpoint struct {
	URL      string `json:"url"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

func (Endpoint) String() string   { return "<Core RPC credentials>" }
func (Endpoint) GoString() string { return "<Core RPC credentials>" }

type Change struct {
	Revision *int64    `json:"revision"`
	Primary  *Endpoint `json:"primary"`
	Reserve  *Endpoint `json:"reserve"`
	Public   bool      `json:"use_public"`
	Backup   *bool     `json:"backup_enabled"`
	Issuance *bool     `json:"issuance_enabled"`
}

type configuration struct {
	Primary *Endpoint `json:"primary,omitempty"`
	Reserve *Endpoint `json:"reserve,omitempty"`
}

// Provider identity excludes issuance policy and the optimistic write revision.
func (c configuration) providerID() [sha256.Size]byte {
	part := func(e *Endpoint) string {
		if e == nil {
			return "\x00"
		}
		return e.URL + "\x00" + e.Username + "\x00" + e.Password + "\x00"
	}
	// NUL is forbidden in every field of a validated endpoint.
	return sha256.Sum256([]byte(part(c.Primary) + part(c.Reserve)))
}

// The API response contains only configuration flags and verified scan observations.
type State struct {
	Revision          int64      `json:"revision"`
	PrimaryConfigured bool       `json:"primary_configured"`
	ReserveConfigured bool       `json:"reserve_configured"`
	BackupEnabled     bool       `json:"backup_enabled"`
	IssuanceEnabled   bool       `json:"issuance_enabled"`
	State             string     `json:"state"`
	Active            string     `json:"active"`
	Height            *uint64    `json:"height"`
	Tip               *uint64    `json:"tip"`
	CheckedAt         *time.Time `json:"checked_at"`
	Webhooks          string     `json:"webhooks"`
}

type flags struct {
	Backup   bool `json:"backup_enabled"`
	Issuance bool `json:"issuance_enabled"`
}

type Store struct {
	db     *sql.DB
	sealed cipher.AEAD
	rails  map[string]*Source
}

func New(db *sql.DB, key []byte) (*Store, error) {
	if db == nil || len(key) != 32 {
		return nil, networksettings.ErrInvalid
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, networksettings.ErrUnavailable
	}
	sealed, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, networksettings.ErrUnavailable
	}
	s := &Store{db: db, sealed: sealed, rails: make(map[string]*Source)}
	s.rails["bitcoin"] = newSource(s, "bitcoin", btcsource.NewPublicBitcoin())
	s.rails["litecoin"] = newSource(s, "litecoin", ltcsource.NewPublicLitecoinArchive())
	return s, nil
}

func (s *Store) Source(network string) *Source { return s.rails[network] }

func purpose(network string, rev int64, f flags) []byte {
	return []byte("huetix/coss/core-rpc/v1/" + network + "/" + strconv.FormatInt(rev, 10) + "/" + strconv.FormatBool(f.Backup) + "/" + strconv.FormatBool(f.Issuance))
}

func (s *Store) load(ctx context.Context, network string) (configuration, flags, int64, error) {
	var o configuration
	var f flags
	var rev int64
	var encrypted, public []byte
	err := s.db.QueryRowContext(ctx, `SELECT revision,settings,sealed FROM huetix_coss.preferences WHERE scope=$1 AND section=$2`, scope, network).Scan(&rev, &public, &encrypted)
	if errors.Is(err, sql.ErrNoRows) {
		return o, flags{Issuance: true}, 0, nil
	}
	if err != nil || rev < 1 || rev > maxRevision || json.Unmarshal(public, &f) != nil || len(encrypted) < 29 || len(encrypted) > 16384 {
		return o, f, 0, networksettings.ErrUnavailable
	}
	plain, err := s.sealed.Open(nil, nil, encrypted, purpose(network, rev, f))
	if err != nil || json.Unmarshal(plain, &o) != nil || !validConfiguration(o, f) {
		return configuration{}, flags{}, 0, networksettings.ErrUnavailable
	}
	return o, f, rev, nil
}

func validEndpoint(e *Endpoint) bool {
	if e == nil || !bscrpc.ValidURL(e.URL) {
		return false
	}
	parsed, err := url.Parse(e.URL)
	if err != nil || parsed.RawQuery != "" || parsed.ForceQuery {
		return false
	}
	if (e.Username == "") != (e.Password == "") || len(e.Username) > 128 || len(e.Password) > 512 || strings.Contains(e.Username, ":") {
		return false
	}
	for _, v := range []string{e.Username, e.Password} {
		for i := 0; i < len(v); i++ {
			if v[i] < '!' || v[i] > '~' {
				return false
			}
		}
	}
	return true
}

func validConfiguration(o configuration, f flags) bool {
	if o.Primary != nil && !validEndpoint(o.Primary) || o.Reserve != nil && !validEndpoint(o.Reserve) {
		return false
	}
	if f.Backup != (o.Reserve != nil) {
		return false
	}
	if o.Reserve == nil {
		return true
	}
	if o.Primary == nil {
		return false
	}
	primary, _ := url.Parse(o.Primary.URL)
	backup, _ := url.Parse(o.Reserve.URL)
	return !strings.EqualFold(primary.Hostname(), backup.Hostname())
}

func (s *Store) Read(ctx context.Context, network string) (State, error) {
	r := s.Source(network)
	if r == nil {
		return State{}, networksettings.ErrInvalid
	}
	c, f, rev, err := s.load(ctx, network)
	if err != nil {
		return State{}, err
	}
	state := State{Revision: rev, PrimaryConfigured: c.Primary != nil, ReserveConfigured: c.Reserve != nil, BackupEnabled: f.Backup, IssuanceEnabled: f.Issuance, State: "pending", Webhooks: "unknown"}
	var fresh bool
	err = s.db.QueryRowContext(ctx, `SELECT c.height,c.checked_at, coalesce(NOT c.incident AND c.checked_at BETWEEN clock_timestamp()-interval '145 seconds' AND clock_timestamp(),false),
 CASE WHEN EXISTS(SELECT 1 FROM huetix_utxo.callback_delivery d JOIN huetix_utxo.callback_outbox o USING(event_id)
  WHERE o.network=$1 AND d.state='retry') THEN 'unavailable'
 WHEN EXISTS(SELECT 1 FROM huetix_utxo.callback_delivery d JOIN huetix_utxo.callback_outbox o USING(event_id)
  WHERE o.network=$1 AND d.state='delivered' AND d.delivered_at>clock_timestamp()-interval '1 day') THEN 'working'
 ELSE 'unknown' END
 FROM huetix_utxo.chains q LEFT JOIN huetix_utxo.cursor c USING(network) WHERE q.network=$1`, r.network).Scan(&state.Height, &state.CheckedAt, &fresh, &state.Webhooks)
	if err != nil {
		return State{}, networksettings.ErrUnavailable
	}
	if result := r.observed.Load(); result != nil && result.providerID == c.providerID() {
		state.Tip = result.tip
		if !result.ok {
			state.State = "unavailable"
		}
		if fresh && result.ok {
			state.State = "ready"
			state.Active = result.role
		}
	}
	return state, nil
}

// Prepare verifies the revision and holds the scanner lock until the handler
// commits or rolls back. External calls never run inside the SQL transaction.
func (s *Store) Prepare(ctx context.Context, network string, in Change) (func(*sql.Tx) error, func(), error) {
	r := s.Source(network)
	if r == nil || in.Revision == nil || *in.Revision < 0 || *in.Revision >= maxRevision || in.Backup == nil || in.Issuance == nil ||
		in.Public && (in.Primary != nil || in.Reserve != nil || *in.Backup) || in.Reserve != nil && !*in.Backup {
		return nil, nil, networksettings.ErrInvalid
	}
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if !r.lock(wait) {
		return nil, nil, networksettings.ErrUnavailable
	}
	o, _, rev, err := s.load(ctx, network)
	if err != nil || rev != *in.Revision {
		r.unlock()
		if err == nil {
			err = networksettings.ErrConflict
		}
		return nil, nil, err
	}
	previous := o.providerID()
	if in.Public {
		o.Primary = nil
	}
	if in.Primary != nil {
		o.Primary = in.Primary
	}
	if !*in.Backup {
		o.Reserve = nil
	}
	if in.Reserve != nil {
		o.Reserve = in.Reserve
	}
	f := flags{Backup: *in.Backup, Issuance: *in.Issuance}
	if !validConfiguration(o, f) {
		r.unlock()
		return nil, nil, networksettings.ErrInvalid
	}
	raw, err := json.Marshal(o)
	if err != nil {
		r.unlock()
		return nil, nil, networksettings.ErrUnavailable
	}
	public, err := json.Marshal(f)
	if err != nil {
		r.unlock()
		return nil, nil, networksettings.ErrUnavailable
	}
	sourceChanged := o.providerID() != previous
	sealed := s.sealed.Seal(nil, nil, raw, purpose(network, rev+1, f))
	return func(tx *sql.Tx) error {
			// Lock order matches issuance, which locks the cursor before reading its
			// policy. Existing invoices never depend on the current issue switch.
			if sourceChanged {
				if _, err := tx.ExecContext(ctx, `UPDATE huetix_utxo.cursor SET checked_at=NULL WHERE network=$1`, r.network); err != nil {
					return networksettings.ErrUnavailable
				}
			} else {
				// Coordinate with an issuance transaction without invalidating the
				// freshness needed by existing checkouts and settlement.
				var height uint64
				err := tx.QueryRowContext(ctx, `SELECT height FROM huetix_utxo.cursor WHERE network=$1 FOR UPDATE`, r.network).Scan(&height)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return networksettings.ErrUnavailable
				}
			}
			result, err := tx.ExecContext(ctx, `INSERT INTO huetix_coss.preferences(scope,section,revision,settings,sealed)
    SELECT $1,$2,1,$4::jsonb,$5 WHERE $3::bigint=0 OR EXISTS (
      SELECT 1 FROM huetix_coss.preferences WHERE scope=$1 AND section=$2 AND revision=$3::bigint)
    ON CONFLICT(scope,section) DO UPDATE SET revision=EXCLUDED.revision+$3::bigint,settings=EXCLUDED.settings,
      sealed=EXCLUDED.sealed,changed_at=clock_timestamp()
    WHERE huetix_coss.preferences.revision=$3::bigint`, scope, network, rev, string(public), sealed)
			if err != nil {
				return networksettings.ErrUnavailable
			}
			rows, err := result.RowsAffected()
			if err != nil {
				return networksettings.ErrUnavailable
			}
			if rows != 1 {
				return networksettings.ErrConflict
			}
			return nil
		}, func() {
			r.unlock()
			if sourceChanged {
				r.notifyScanner()
			}
		}, nil
}
