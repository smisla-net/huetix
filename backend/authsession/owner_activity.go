package authsession

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"sort"
	"time"
)

// OwnerActivity is a display row for the current in-memory registry. Its
// public reference is bound to the requesting session. It is not a bearer.
type OwnerActivity struct {
	ID      string    `json:"id"`
	Device  string    `json:"device"`
	Peer    string    `json:"ip"`
	Mobile  bool      `json:"mobile"`
	Current bool      `json:"current"`
	Created time.Time `json:"created"`
	Seen    time.Time `json:"seen"`
}

type ownerAccess struct {
	seen   time.Time
	peer   netip.Addr
	device string
	mobile bool
}

// ObserveOwner is called after owner and CSRF checks. Only a coarse client
// label and the transport peer live in memory with the session. No raw user
// agent, proxy headers, persistent record or sliding expiry.
func (r *Registry) ObserveOwner(token, device string, peer netip.Addr, mobile bool) {
	id, ok := identifier(token)
	if !ok || len(device) > 64 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, found := r.entries[id]
	now := r.now()
	if !found || r.credentialQuarantined || entry.session.PrincipalID != "" || !now.Before(entry.session.Expires) {
		return
	}
	entry.ownerAccess = ownerAccess{seen: now, device: device, mobile: mobile, peer: peer}
	r.entries[id] = entry
}

// OwnerSessions reads the current owner's devices and optionally ends an
// exact set that the same session previously observed. Validate everything
// under the registry lock before deleting anything. A changed credential
// generation, a different principal, and the caller are never targets.
func (r *Registry) OwnerSessions(token string, end []string) ([]OwnerActivity, bool) {
	current, ok := identifier(token)
	if !ok || len(end) >= Capacity {
		return nil, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	actor, found := r.entries[current]
	now := r.now()
	if !found || r.credentialQuarantined || actor.session.PrincipalID != "" || !now.Before(actor.session.Expires) {
		return nil, false
	}
	rows := make([]OwnerActivity, 0, len(r.entries))
	pending := make(map[string]bool, len(end))
	for _, ref := range end {
		if len(ref) != 64 || pending[ref] {
			return nil, false
		}
		pending[ref] = true
	}
	var revoke [][32]byte
	for id, entry := range r.entries {
		if entry.session.PrincipalID != "" || entry.session.Admin != actor.session.Admin || entry.ownerGeneration != actor.ownerGeneration || !now.Before(entry.session.Expires) {
			continue
		}
		ref := "current"
		if id != current {
			mac := hmac.New(sha256.New, current[:])
			mac.Write([]byte("huetix-owner-session-ref-v1\x00"))
			mac.Write(id[:])
			ref = hex.EncodeToString(mac.Sum(nil))
			if pending[ref] {
				revoke = append(revoke, id)
				delete(pending, ref)
				continue
			}
		}
		a := entry.ownerAccess
		ip := ""
		if a.peer.IsValid() {
			ip = a.peer.String()
		}
		if a.seen.IsZero() {
			a.seen = entry.session.Created
		}
		rows = append(rows, OwnerActivity{ID: ref, Created: entry.session.Created, Seen: a.seen, Current: id == current, Device: a.device, Mobile: a.mobile, Peer: ip})
	}
	if len(pending) != 0 {
		return nil, false
	}
	for _, id := range revoke {
		delete(r.entries, id)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Current != rows[j].Current {
			return rows[i].Current
		}
		if rows[i].Seen.Equal(rows[j].Seen) {
			return rows[i].ID < rows[j].ID
		}
		return rows[i].Seen.After(rows[j].Seen)
	})
	return rows, true
}
