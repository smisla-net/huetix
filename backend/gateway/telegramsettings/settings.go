// Package telegramsettings defines project-only Telegram routing. Nothing in
// this package sends a message, loads a global recipient, or touches payments.
package telegramsettings

import (
	"errors"
	"math"
	"regexp"
	"sort"
	"strconv"
)

var (
	ErrInvalid    = errors.New("invalid project Telegram settings")
	ErrConflict   = errors.New("project Telegram settings revision changed")
	ErrUnverified = errors.New("project Telegram destination not verified")
)

const (
	Global           = "global"
	Project          = "project"
	InvoiceCreated   = "invoice.created"
	PaymentConfirmed = "payment.confirmed"
	SupportMessage   = "support.message"
	MaxRoutes        = 16
)

var (
	projectPattern = regexp.MustCompile(`^prj_[0-9a-f]{32}$`)
	destPattern    = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)
)

// Bot identifies a specific configured credential, not merely a bot mode.
// The credential provider must never return a different generation or fall back.
type Bot struct {
	Mode       string
	ID         int64
	Generation int64
}

func (b Bot) valid() bool {
	return (b.Mode == Global || b.Mode == Project) && validBotID(b.ID) && b.Generation > 0
}

// Destination is a named chat/topic pair. Assign the same event to multiple
// destinations to fan out; assign different topics of a chat as distinct names.
// A nil/absent topic is represented by ThreadID=0 only, never a failure fallback.
type Destination struct {
	ID               string
	ChatID           int64
	ThreadID         int64
	Locale           string
	InvoiceCreated   bool
	PaymentConfirmed bool
	SupportMessage   bool `json:",omitempty"`
}

// ParseIDs is for textual HTTP/form input. It deliberately rejects floats,
// whitespace, leading zeros and usernames instead of silently normalizing.
func ParseIDs(chat, thread string) (int64, int64, error) {
	c, err := strconv.ParseInt(chat, 10, 64)
	if err != nil || strconv.FormatInt(c, 10) != chat || !validChat(c) {
		return 0, 0, ErrInvalid
	}
	if thread == "" {
		return c, 0, nil
	}
	t, err := strconv.ParseInt(thread, 10, 32)
	if err != nil || t <= 0 || strconv.FormatInt(t, 10) != thread {
		return 0, 0, ErrInvalid
	}
	return c, t, nil
}

func validChat(id int64) bool { return id != 0 && id >= -(1<<52-1) && id <= 1<<52-1 }

func (d Destination) valid() bool {
	return destPattern.MatchString(d.ID) && validChat(d.ChatID) && d.ThreadID >= 0 && d.ThreadID <= math.MaxInt32 &&
		(d.Locale == "ru" || d.Locale == "en" || d.Locale == "zh-CN")
}

// Route.Revision identifies this destination version rather than the aggregate
// CAS version. A change to an unrelated route does not cancel queued deliveries.
// Route.Active is set only when a synthetic test was accepted at this exact
// destination and the authenticated operator presented the code received there.
type Route struct {
	Destination
	Active   bool
	Revision int64
	// Support has its own admission boundary. A subscription change must
	// neither cancel an invoice delivery nor replay old support messages.
	SupportRevision int64 `json:",omitempty"`
	SupportSince    int64 `json:",omitempty"`
}

// Snapshot is a server-internal persistence DTO. Load only from trusted storage,
// never directly from an HTTP request: an owner cannot submit Active or Revision.
// It contains neither a token nor any shared/admin chat ID.
type Snapshot struct {
	ProjectID string
	Revision  int64
	Bot       Bot
	Routes    []Route
}

func New(projectID string) (Snapshot, error) {
	if !projectPattern.MatchString(projectID) {
		return Snapshot{}, ErrInvalid
	}
	return Snapshot{ProjectID: projectID}, nil
}

func (s Snapshot) validate() error {
	if !projectPattern.MatchString(s.ProjectID) || s.Revision < 0 || len(s.Routes) > MaxRoutes {
		return ErrInvalid
	}
	if s.Revision == 0 {
		if len(s.Routes) != 0 || s.Bot != (Bot{}) {
			return ErrInvalid
		}
		return nil
	}
	if !s.Bot.valid() {
		return ErrInvalid
	}
	seen := make(map[string]bool, len(s.Routes))
	// Avoid accidentally sending the same event twice to one chat/topic under
	// two nicknames. Many different chat/topic pairs can receive each event.
	type location struct{ chat, thread int64 }
	seenTargets := make(map[location]bool, len(s.Routes))
	for _, r := range s.Routes {
		k := location{r.ChatID, r.ThreadID}
		if !r.Destination.valid() || r.Revision <= 0 || r.Revision > s.Revision || seen[r.ID] || seenTargets[k] {
			return ErrInvalid
		}
		seen[r.ID], seenTargets[k] = true, true
	}
	return nil
}

func (s Snapshot) next(expected int64) (Snapshot, error) {
	if err := s.validate(); err != nil {
		return Snapshot{}, err
	}
	if expected != s.Revision {
		return Snapshot{}, ErrConflict
	}
	if s.Revision == math.MaxInt64 {
		return Snapshot{}, ErrInvalid
	}
	s.Revision++
	s.Routes = append([]Route(nil), s.Routes...)
	return s, nil
}

// Replace updates the bot and entire route set. New, moved, or renamed routes
// and a changed bot (including rotation) always require a fresh test. Muting or
// changing the locale does not change who receives data. To revoke trust use
// Disable, which also requires a new test before reactivation.
func (s Snapshot) Replace(expected int64, bot Bot, dests []Destination) (Snapshot, error) {
	if !bot.valid() || len(dests) > MaxRoutes {
		return Snapshot{}, ErrInvalid
	}
	n, err := s.next(expected)
	if err != nil {
		return Snapshot{}, err
	}
	if s.Bot.Mode == bot.Mode && (bot.Generation < s.Bot.Generation || (s.Bot.ID != bot.ID && bot.Generation == s.Bot.Generation)) {
		return Snapshot{}, ErrInvalid
	}
	n.Bot = bot
	n.Routes = make([]Route, 0, len(dests))
	for _, d := range dests {
		r := Route{Destination: d, Revision: n.Revision}
		if s.Bot == bot {
			for _, old := range s.Routes {
				if old.ID == d.ID && old.ChatID == d.ChatID && old.ThreadID == d.ThreadID {
					r.Active = old.Active
					same := old.Destination
					if old.Active {
						same.SupportMessage = d.SupportMessage
					}
					if same == d {
						r.Revision = old.Revision
					}
					break
				}
			}
		}
		n.Routes = append(n.Routes, r)
	}
	sort.Slice(n.Routes, func(i, j int) bool { return n.Routes[i].ID < n.Routes[j].ID })
	if err = n.validate(); err != nil {
		return Snapshot{}, err
	}
	return n, nil
}

func (s Snapshot) Disable(expected int64, id string) (Snapshot, error) {
	n, err := s.next(expected)
	if err != nil {
		return Snapshot{}, err
	}
	for i := range n.Routes {
		if n.Routes[i].ID == id {
			n.Routes[i].Active = false
			n.Routes[i].Revision = n.Revision
			return n, nil
		}
	}
	return Snapshot{}, ErrInvalid
}

// Binding is the complete active projection for the PG capture table. Replace
// rows atomically with the settings write (compare-and-swap within the same
// transaction and project ownership check). Absence means muted/OFF.
type Binding struct {
	ProjectID, EventKind, DestinationID string
	Slot                                int16
	Revision                            int64
}

func (s Snapshot) ActiveBindings() ([]Binding, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	var out []Binding
	rows := append([]Route(nil), s.Routes...)
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	for i, r := range rows {
		if !r.Active {
			continue
		}
		for _, t := range []struct {
			kind string
			on   bool
		}{{InvoiceCreated, r.InvoiceCreated}, {PaymentConfirmed, r.PaymentConfirmed}} {
			if t.on {
				out = append(out, Binding{s.ProjectID, t.kind, r.ID, int16(i + 1), r.Revision})
			}
		}
	}
	return out, nil
}

// Resolve rechecks the current project, event, destination and version. Never
// use a cancelled/stale intent with the latest chat, topic, or bot.
func (s Snapshot) Resolve(projectID, event, id string, revision int64) (Route, Bot, error) {
	if err := s.validate(); err != nil {
		return Route{}, Bot{}, err
	}
	if s.ProjectID != projectID {
		return Route{}, Bot{}, ErrConflict
	}
	for _, r := range s.Routes {
		if r.ID == id && event == SupportMessage {
			if revision <= 0 || r.SupportRevision != revision || r.SupportSince <= 0 || !r.Active || !r.SupportMessage {
				return Route{}, Bot{}, ErrUnverified
			}
			return r, s.Bot, nil
		}
		if r.ID == id && r.Revision != revision {
			return Route{}, Bot{}, ErrConflict
		}
		if r.ID == id && r.Active && ((event == InvoiceCreated && r.InvoiceCreated) || (event == PaymentConfirmed && r.PaymentConfirmed)) {
			return r, s.Bot, nil
		}
	}
	return Route{}, Bot{}, ErrUnverified
}
