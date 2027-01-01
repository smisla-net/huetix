// Package authsession implements the bounded, single-instance ADR-0010 registry.
// Restart discards all sessions. It is not a durable/MFA production auth design.
package authsession

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"sync"
	"time"
)

const TTL = 24 * time.Hour
const Capacity = 64

var ErrCapacity = errors.New("auth session capacity")
var ErrEntropy = errors.New("auth session entropy unavailable")
var ErrInvalidAdmin = errors.New("auth session administrator required")
var ErrInvalidGeneration = errors.New("auth session credential generation required")
var ErrCredentialQuarantined = errors.New("auth credential outcome unresolved")

type PrincipalID string

func (id PrincipalID) Valid() bool {
	if len(id) != 64 {
		return false
	}
	for _, c := range string(id) {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

type Session struct {
	Admin       string
	PrincipalID PrincipalID
	Created     time.Time
	Expires     time.Time
}

type sessionEntry struct {
	ownerAccess     ownerAccess
	session         Session
	ownerGeneration int64 // Nonzero only for the owner generation prototype.
}

type Registry struct {
	// Credential lock precedes mu: password verification/admission and password
	// commit/revoke-all share this boundary. Lookup/logout never take Credential.
	Credential            sync.Mutex
	mu                    sync.Mutex
	entries               map[[32]byte]sessionEntry
	credentialQuarantined bool
	now                   func() time.Time
	random                io.Reader
}

func New() *Registry { return NewWith(time.Now, rand.Reader) }

// NewWith injects clock/entropy for actual-handler tests; not runtime policy.
func NewWith(now func() time.Time, random io.Reader) *Registry {
	return &Registry{entries: make(map[[32]byte]sessionEntry), now: now, random: random}
}

func identifier(token string) ([32]byte, bool) {
	if len(token) != 64 {
		return [32]byte{}, false
	}
	for _, c := range token {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return [32]byte{}, false
		}
	}
	return sha256.Sum256([]byte(token)), true
}

func (r *Registry) Mint(admin string) (string, error) {
	return r.mint(admin, "", 0)
}

// MintWithPrincipal binds a server-resolved immutable operator principal to the session.
func (r *Registry) MintWithPrincipal(admin string, principalID PrincipalID) (string, error) {
	if !principalID.Valid() {
		return "", ErrInvalidAdmin
	}
	return r.mint(admin, string(principalID), 0)
}

// MintAtOwnerGeneration is for a server-side password and MFA decision
// bound to its exact positive generation. It does not check that generation;
// future DB-backed users must revalidate it before use. Generic Lookup will
// not return this bearer, and a legacy bearer is not an adopted bearer.
func (r *Registry) MintAtOwnerGeneration(admin string, generation int64) (string, error) {
	if generation <= 0 {
		return "", ErrInvalidGeneration
	}
	return r.mint(admin, "", generation)
}

func (r *Registry) mint(admin, principalID string, generation int64) (string, error) {
	// Reject ambiguous administrators before time, entropy or session mutation.
	if strings.TrimSpace(admin) == "" {
		return "", ErrInvalidAdmin
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.credentialQuarantined {
		return "", ErrCredentialQuarantined
	}
	now := r.now()
	for id, entry := range r.entries {
		if !now.Before(entry.session.Expires) {
			delete(r.entries, id)
		}
	}
	if len(r.entries) >= Capacity {
		return "", ErrCapacity
	}
	// A collision must never overwrite an active operator. Refuse after bounded
	// entropy attempts; there is no clock/ID/IP-based fallback.
	for attempt := 0; attempt < 4; attempt++ {
		var bytes [32]byte
		if _, err := io.ReadFull(r.random, bytes[:]); err != nil {
			return "", ErrEntropy
		}
		token := hex.EncodeToString(bytes[:])
		id, _ := identifier(token)
		if _, exists := r.entries[id]; exists {
			continue
		}
		r.entries[id] = sessionEntry{
			session:         Session{Admin: admin, PrincipalID: PrincipalID(principalID), Created: now, Expires: now.Add(TTL)},
			ownerGeneration: generation,
		}
		return token, nil
	}
	return "", ErrEntropy
}

// Lookup returns a bounded internal reason; externally all failures collapse.
func (r *Registry) Lookup(token string) (Session, string) {
	session, _, reason := r.lookup(token, false)
	return session, reason
}

// LookupOwnerGeneration reads a typed owner-only session and its saved epoch.
// It never makes a local session current in the authoritative credential store.
func (r *Registry) LookupOwnerGeneration(token string) (Session, int64, string) {
	return r.lookup(token, true)
}

func (r *Registry) lookup(token string, ownerGeneration bool) (Session, int64, string) {
	if token == "" {
		return Session{}, 0, "missing_token"
	}
	id, valid := identifier(token)
	if !valid {
		return Session{}, 0, "malformed_token"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.credentialQuarantined {
		return Session{}, 0, "unknown_token"
	}
	entry, ok := r.entries[id]
	if !ok || (entry.ownerGeneration > 0) != ownerGeneration {
		return Session{}, 0, "unknown_token"
	}
	if !r.now().Before(entry.session.Expires) {
		delete(r.entries, id)
		return Session{}, 0, "expired_token"
	}
	return entry.session, entry.ownerGeneration, "valid_token"
}

func (r *Registry) Revoke(token string) {
	id, valid := identifier(token)
	if !valid {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.entries, id)
}

// Caller changing credentials must hold Credential until commit and RevokeAll.
func (r *Registry) RevokeAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.entries)
}

// QuarantineCredentials is an irreversible process-local admission stop for
// an unknown password COMMIT. The caller holds Credential. Never clear this
// on an ordinary request or RevokeAll; controlled recovery replaces the registry
// only after the outstanding database transaction has settled.
func (r *Registry) QuarantineCredentials() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.credentialQuarantined = true
	clear(r.entries)
}

// CredentialsQuarantined permits handlers to fail before reading credentials
// or attempting another write. Mint and Lookup also enforce this state.
func (r *Registry) CredentialsQuarantined() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.credentialQuarantined
}
