package telegramsettings

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"time"
)

// A Code may be revealed only to the synthetic Telegram sender. It must never
// be returned by the request-test endpoint. Formatting/JSON does not reveal it.
type Code struct{ value func() string }

func (c Code) ForSyntheticMessage() string {
	if c.value == nil {
		return ""
	}
	return c.value()
}
func (Code) String() string               { return "[redacted]" }
func (Code) GoString() string             { return "[redacted]" }
func (Code) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

// Challenge is a trusted server record, not request data. The store must
// supersede prior challenges for the same actor/project/destination on issue.
// Only its digest is stored, not the human-presented code.
type Challenge struct {
	ProjectID, DestinationID, Actor string
	Revision                        int64
	Bot                             Bot
	ChatID, ThreadID                int64
	IssuedAt, ExpiresAt             time.Time
	Digest                          [32]byte
	AcceptedMessageID               int64
}

const ChallengeTTL = 10 * time.Minute

func (s Snapshot) BeginTest(expected int64, id, actor string, now time.Time) (Challenge, Code, error) {
	if err := s.validate(); err != nil {
		return Challenge{}, Code{}, err
	}
	if s.Revision != expected {
		return Challenge{}, Code{}, ErrConflict
	}
	if actor == "" || len(actor) > 256 || now.IsZero() {
		return Challenge{}, Code{}, ErrInvalid
	}
	for _, r := range s.Routes {
		if r.ID != id {
			continue
		}
		raw := make([]byte, 16)
		if _, err := rand.Read(raw); err != nil {
			return Challenge{}, Code{}, err
		}
		value := hex.EncodeToString(raw)
		return Challenge{ProjectID: s.ProjectID, DestinationID: id, Actor: actor, Revision: r.Revision, Bot: s.Bot, ChatID: r.ChatID, ThreadID: r.ThreadID, IssuedAt: now, ExpiresAt: now.Add(ChallengeTTL), Digest: sha256.Sum256([]byte(value))}, Code{func() string { return value }}, nil
	}
	return Challenge{}, Code{}, ErrInvalid
}

func (c Challenge) current(s Snapshot, now time.Time) bool {
	if c.ProjectID != s.ProjectID || c.Bot != s.Bot || c.Actor == "" ||
		c.IssuedAt.IsZero() || c.ExpiresAt.Sub(c.IssuedAt) != ChallengeTTL || now.Before(c.IssuedAt) || !now.Before(c.ExpiresAt) {
		return false
	}
	for _, r := range s.Routes {
		if r.ID == c.DestinationID && r.Revision == c.Revision && r.ChatID == c.ChatID && r.ThreadID == c.ThreadID {
			return true
		}
	}
	return false
}

// Accepted is called only with trusted fields parsed from Telegram's successful
// response to THIS test, never with a receipt supplied by the operator. This is
// reachability, not authority to send project facts: Confirm is still required.
func (s Snapshot) Accepted(c Challenge, chat, thread, messageID int64, now time.Time) (Challenge, error) {
	if err := s.validate(); err != nil {
		return Challenge{}, err
	}
	if !c.current(s, now) || c.AcceptedMessageID != 0 || chat != c.ChatID || thread != c.ThreadID || messageID <= 0 {
		return Challenge{}, ErrUnverified
	}
	c.AcceptedMessageID = messageID
	return c, nil
}

// Confirm runs against the authenticated operator and the currently saved,
// sender-accepted challenge. Persist via atomic project revision CAS + binding
// replacement + challenge consumption. The new revision prevents proof replay.
func (s Snapshot) Confirm(expected int64, c Challenge, actor, presented string, now time.Time) (Snapshot, error) {
	n, err := s.next(expected)
	if err != nil {
		return Snapshot{}, err
	}
	if !c.current(s, now) || c.Actor != actor || c.AcceptedMessageID <= 0 || len(presented) != 32 {
		return Snapshot{}, ErrUnverified
	}
	digest := sha256.Sum256([]byte(presented))
	if subtle.ConstantTimeCompare(digest[:], c.Digest[:]) != 1 {
		return Snapshot{}, ErrUnverified
	}
	for i := range n.Routes {
		if n.Routes[i].ID == c.DestinationID {
			n.Routes[i].Active = true
			n.Routes[i].Revision = n.Revision
			return n, nil
		}
	}
	return Snapshot{}, ErrUnverified
}
