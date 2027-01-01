// Package checkoutsupport is the dormant checkout-scoped support contract.
// It contains no payment writes, checkout routes, bot credentials or transport.
package checkoutsupport

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	ErrAccess      = errors.New("support access unavailable")
	ErrInvalid     = errors.New("invalid support request")
	ErrCapacity    = errors.New("support capacity reached")
	ErrConflict    = errors.New("support message key already used")
	ErrUnavailable = errors.New("support temporarily unavailable")

	projectPattern = regexp.MustCompile(`^prj_[0-9a-f]{32}$`)
	tradePattern   = regexp.MustCompile(`^[A-Za-z0-9]{18}$`)
)

const (
	TicketTTL             = 7 * 24 * time.Hour
	MaxTicketsPerCheckout = 5
	MaxMessagesPerTicket  = 64
	MaxMessageBytes       = 2000
	MaxReadMessages       = 24
)

// Scope is derived by the application from a saved checkout under its
// ordinary buyer ingress rules. It is not a guest capability or permission.
type Scope struct{ project, trade string }

func CheckoutScope(project, trade string) (Scope, error) {
	s := Scope{project, trade}
	if !s.valid() {
		return Scope{}, ErrInvalid
	}
	return s, nil
}

func (s Scope) valid() bool {
	return projectPattern.MatchString(s.project) && tradePattern.MatchString(s.trade)
}
func (s Scope) Project() string { return s.project }
func (s Scope) Trade() string   { return s.trade }

// GuestKey is random access to exactly one ticket, not a buyer identity or
// substitute for an authenticated checkout owner. Transport must put it
// only in an HttpOnly, Secure, path-scoped cookie, never in a log or URL.
type GuestKey struct{ raw [32]byte }

func (GuestKey) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "[REDACTED]") }

func (k GuestKey) Token() string {
	if k == (GuestKey{}) {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(k.raw[:])
}

func ParseGuestKey(encoded string) (GuestKey, error) {
	var k GuestKey
	if len(encoded) != base64.RawURLEncoding.EncodedLen(len(k.raw)) {
		return k, ErrAccess
	}
	if n, err := base64.RawURLEncoding.Strict().Decode(k.raw[:], []byte(encoded)); err != nil || n != len(k.raw) || k == (GuestKey{}) {
		return GuestKey{}, ErrAccess
	}
	return k, nil
}

func (k GuestKey) digest() [sha256.Size]byte {
	// Cryptographically random bearer, never retained in the store.
	return sha256.Sum256(append([]byte("huetix-checkout-support-guest-v1\x00"), k.raw[:]...))
}

type TicketID struct{ value string }

func ParseTicketID(text string) (TicketID, error) {
	if !validKey16(text) {
		return TicketID{}, ErrAccess
	}
	return TicketID{text}, nil
}

func (id TicketID) String() string { return id.value }

func validKey16(encoded string) bool {
	var key [16]byte
	if len(encoded) != base64.RawURLEncoding.EncodedLen(len(key)) {
		return false
	}
	n, err := base64.RawURLEncoding.Strict().Decode(key[:], []byte(encoded))
	return err == nil && n == len(key) && key != ([16]byte{})
}

type Opened struct {
	ID        TicketID
	Key       GuestKey
	ExpiresAt time.Time
}

type Author string

const (
	Buyer   Author = "buyer"
	Support Author = "support"
)

// Message contains no user or bot identity. Escape Content as text on both
// the checkout and bridges; never interpolate it into Markdown, HTML or SQL.
type Message struct {
	Sequence uint64
	Author   Author
	Content  string
	At       time.Time
}

type savedMessage struct {
	message    Message
	requestKey string
}

// Ticket and its mutable messages belong to one transaction. Adapters do
// not receive the guest secret; only the domain-separated digest is stored.
type Ticket struct {
	scope    Scope
	id       TicketID
	digest   [sha256.Size]byte
	webEpoch int64
	opened   time.Time
	expires  time.Time
	messages []savedMessage
}

// Store is intentionally checkout-support-only. A persistent implementation
// owns the transaction, atomically enforces the per-checkout ticket cap,
// and supplies database time. Within must load exactly one row by both scope
// columns AND opaque ID with a row lock, checking the cap before allocation.
// It must discard mutations if fn fails or a transaction cannot commit.
// Insert must refuse on an ID collision (never replace an existing ticket)
// and enforce the cap until their TTL expires. It sets opened/expires from
// its own clock and returns that committed open instant. Real storage must also purge
// expired data using a separate support-only retention job.
type Store interface {
	Insert(context.Context, Ticket, time.Duration, int) (time.Time, error)
	Within(context.Context, Scope, TicketID, func(*Ticket, time.Time) error) error
}

// CheckoutEvidence is a deliberately small safe projection loaded from the
// exact saved scope. It must not perform any settlement, refresh a quote,
// return buyer identifiers or copy a raw payment row.
type CheckoutEvidence func(context.Context, Scope) (PaymentSummary, error)

// StaffAuthorization is invoked at the entry point and again inside the
// locked operation. It must be bound to an actual owner/store session or a
// separately authenticated exact forum update, not caller input. A later
// durable adapter must fence revocation on this same support transaction.
type StaffAuthorization func(context.Context, Scope) error

// Service stays dormant until a checkout HTTP adapter and scoped durable
// store are wired. It does not authorize a trade by syntactic ID alone.
type Service struct {
	store    Store
	checkout CheckoutEvidence
	random   io.Reader
}

func New(store Store, checkout CheckoutEvidence) (*Service, error) {
	if store == nil || checkout == nil {
		return nil, ErrUnavailable
	}
	return &Service{store: store, checkout: checkout, random: rand.Reader}, nil
}

func (s *Service) Open(ctx context.Context, scope Scope) (Opened, error) {
	var zero Opened
	if !scope.valid() {
		return zero, ErrAccess
	}
	// The lookup is permission/eligibility only; it is never copied into
	// the chat and may independently limit the age of a saved checkout.
	summary, err := s.checkout(ctx, scope)
	if err != nil || !summary.valid() {
		return zero, ErrAccess
	}
	var idRaw [16]byte
	var key GuestKey
	if _, err = io.ReadFull(s.random, idRaw[:]); err != nil {
		return zero, ErrUnavailable
	}
	if _, err = io.ReadFull(s.random, key.raw[:]); err != nil || key == (GuestKey{}) {
		return zero, ErrUnavailable
	}
	id, err := ParseTicketID(base64.RawURLEncoding.EncodeToString(idRaw[:]))
	if err != nil || ctx.Err() != nil {
		return zero, ErrUnavailable
	}
	t := Ticket{scope: scope, id: id, digest: key.digest()}
	at, err := s.store.Insert(ctx, t, TicketTTL, MaxTicketsPerCheckout)
	if err != nil {
		return zero, clientError(err)
	}
	if at.IsZero() {
		return zero, ErrUnavailable
	}
	return Opened{ID: id, Key: key, ExpiresAt: at.UTC().Truncate(time.Microsecond).Add(TicketTTL)}, nil
}

func (s *Service) GuestSend(ctx context.Context, scope Scope, id TicketID, key GuestKey, requestKey, body string) (Message, error) {
	return s.write(ctx, scope, id, key, nil, Buyer, requestKey, body)
}

func (s *Service) StaffSend(ctx context.Context, scope Scope, id TicketID, authorize StaffAuthorization, requestKey, body string) (Message, error) {
	if authorize == nil {
		return Message{}, ErrAccess
	}
	return s.write(ctx, scope, id, GuestKey{}, authorize, Support, requestKey, body)
}

func (s *Service) write(ctx context.Context, scope Scope, id TicketID, key GuestKey, auth StaffAuthorization, actor Author, requestKey, body string) (Message, error) {
	var out Message
	body, ok := plainText(body)
	if !ok || !validKey16(requestKey) {
		return out, ErrInvalid
	}
	err := s.withTicket(ctx, scope, id, key, auth, func(t *Ticket, now time.Time) error {
		for _, previous := range t.messages {
			if previous.message.Author != actor || previous.requestKey != requestKey {
				continue
			}
			if previous.message.Content != body {
				return ErrConflict
			}
			out = previous.message
			return nil
		}
		if len(t.messages) >= MaxMessagesPerTicket {
			return ErrCapacity
		}
		out = Message{Sequence: uint64(len(t.messages)) + 1, Author: actor, Content: body, At: now}
		t.messages = append(t.messages, savedMessage{message: out, requestKey: requestKey})
		return nil
	})
	if err != nil {
		return Message{}, err
	}
	return out, nil
}

func (s *Service) GuestRead(ctx context.Context, scope Scope, id TicketID, key GuestKey, after uint64) ([]Message, error) {
	return s.read(ctx, scope, id, key, nil, after)
}

func (s *Service) StaffRead(ctx context.Context, scope Scope, id TicketID, auth StaffAuthorization, after uint64) ([]Message, error) {
	if auth == nil {
		return nil, ErrAccess
	}
	return s.read(ctx, scope, id, GuestKey{}, auth, after)
}

func (s *Service) read(ctx context.Context, scope Scope, id TicketID, key GuestKey, auth StaffAuthorization, after uint64) ([]Message, error) {
	return s.readPage(ctx, scope, id, key, auth, after, nil)
}

type guestReadClock struct {
	epoch        int64
	now, expires time.Time
}

// The same locked read supplies rows and the clock for the optional proof.
// No clock leaves a refused or uncommitted transaction.
func (s *Service) readPage(ctx context.Context, scope Scope, id TicketID, key GuestKey, auth StaffAuthorization,
	after uint64, clock *guestReadClock) ([]Message, error) {
	if after > MaxMessagesPerTicket {
		return nil, ErrInvalid
	}
	var observed guestReadClock
	out := make([]Message, 0, MaxReadMessages)
	err := s.withTicket(ctx, scope, id, key, auth, func(t *Ticket, now time.Time) error {
		if clock != nil {
			if auth != nil || t.webEpoch <= 0 {
				return ErrAccess
			}
			observed = guestReadClock{epoch: t.webEpoch, now: now, expires: t.expires}
		}
		for _, m := range t.messages {
			if m.message.Sequence > after && len(out) < MaxReadMessages {
				out = append(out, m.message)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if clock != nil {
		*clock = observed
	}
	return out, nil
}

func (s *Service) withTicket(ctx context.Context, scope Scope, id TicketID, key GuestKey, auth StaffAuthorization, fn func(*Ticket, time.Time) error) error {
	if !scope.valid() || !validKey16(id.value) || (auth == nil && key == (GuestKey{})) {
		return ErrAccess
	}
	if auth != nil && auth(ctx, scope) != nil {
		return ErrAccess
	}
	d := key.digest()
	err := s.store.Within(ctx, scope, id, func(t *Ticket, at time.Time) error {
		if t == nil || t.scope != scope || t.id != id || (auth == nil && subtle.ConstantTimeCompare(t.digest[:], d[:]) != 1) {
			return ErrAccess
		}
		if at.IsZero() || t.opened.IsZero() || !t.expires.Equal(t.opened.Add(TicketTTL)) || at.Before(t.opened) ||
			!at.Before(t.expires) || len(t.messages) > MaxMessagesPerTicket {
			return ErrAccess
		}
		if err := ctx.Err(); err != nil {
			return ErrUnavailable
		}
		if auth != nil && auth(ctx, scope) != nil {
			return ErrAccess
		}
		return fn(t, at.UTC().Truncate(time.Microsecond))
	})
	return clientError(err)
}

func plainText(body string) (string, bool) {
	if len(body) == 0 || len(body) > MaxMessageBytes || !utf8.ValidString(body) {
		return "", false
	}
	for _, c := range body {
		if (c != '\n' && unicode.IsControl(c)) || (c >= 0x202a && c <= 0x202e) || (c >= 0x2066 && c <= 0x2069) {
			return "", false
		}
	}
	body = strings.TrimSpace(body)
	return body, body != ""
}

func clientError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrAccess):
		return ErrAccess
	case errors.Is(err, ErrConflict):
		return ErrConflict
	case errors.Is(err, ErrCapacity):
		return ErrCapacity
	default:
		return ErrUnavailable
	}
}

type PaymentStatus string

const (
	Waiting    PaymentStatus = "waiting"
	Confirming PaymentStatus = "confirming"
	Paid       PaymentStatus = "paid"
	Expired    PaymentStatus = "expired"
	Cancelled  PaymentStatus = "cancelled"
)

// PaymentSummary is the entire /info payload. The source must return a
// verified matching saved checkout, never an inferred transfer or user data.
type PaymentSummary struct {
	Method string        `json:"method"`
	Status PaymentStatus `json:"status"`
}

func (s PaymentSummary) valid() bool {
	switch s.Method {
	case "usdt.bep20", "usdc.bep20", "bsc.bnb", "ton.gram", "usdt.ton", "tron.trx", "usdt.trc20", "usdt.erc20", "usdc.erc20", "ethereum.eth":
	default:
		return false
	}
	switch s.Status {
	case Waiting, Confirming, Paid, Expired, Cancelled:
		return true
	default:
		return false
	}
}

// StaffInfo only reads the projected state for the bound ticket. A support
// request cannot update the payment, retry callbacks or expose raw facts.
func (s *Service) StaffInfo(ctx context.Context, scope Scope, id TicketID, auth StaffAuthorization) (PaymentSummary, error) {
	var out PaymentSummary
	if auth == nil {
		return out, ErrAccess
	}
	err := s.withTicket(ctx, scope, id, GuestKey{}, auth, func(_ *Ticket, _ time.Time) error {
		summary, err := s.checkout(ctx, scope)
		if err != nil || !summary.valid() {
			return ErrUnavailable
		}
		out = summary
		return nil
	})
	if err != nil {
		return PaymentSummary{}, err
	}
	return out, nil
}

type TelegramMode string

const (
	TelegramOff             TelegramMode = "off"
	TelegramGlobal          TelegramMode = "global"
	TelegramDedicated       TelegramMode = "dedicated"
	maxTelegramUserID                    = (1 << 52) - 1
	maxTelegramThreadID                  = (1 << 31) - 1
	maxTelegramAllowedUsers              = 32
)

type TelegramSetup struct {
	Project              string
	Mode                 TelegramMode
	Revision             int64
	BotID, BotGeneration int64
	ForumChatID          int64
	OperatorAllowlist    []int64
	StoreAllowlist       []int64
}

// TelegramPolicy captures the current scoped settings, not a credential or
// permission to send. Mutating the source input cannot change the allowlist.
type TelegramPolicy struct {
	project                                string
	mode                                   TelegramMode
	revision, botID, botGeneration, chatID int64
	allowed                                []int64
}

func NewTelegramPolicy(c TelegramSetup) (TelegramPolicy, error) {
	var zero TelegramPolicy
	if !projectPattern.MatchString(c.Project) || c.Revision <= 0 {
		return zero, ErrInvalid
	}
	p := TelegramPolicy{project: c.Project, mode: c.Mode, revision: c.Revision, botID: c.BotID, botGeneration: c.BotGeneration, chatID: c.ForumChatID}
	if c.Mode == TelegramOff {
		if c.BotID != 0 || c.BotGeneration != 0 || c.ForumChatID != 0 || len(c.OperatorAllowlist) != 0 || len(c.StoreAllowlist) != 0 {
			return zero, ErrInvalid
		}
		return p, nil
	}
	if !validTelegramUserID(c.BotID) || c.BotGeneration <= 0 || c.ForumChatID >= 0 || c.ForumChatID < -maxTelegramUserID {
		return zero, ErrInvalid
	}
	var selected []int64
	switch c.Mode {
	case TelegramGlobal:
		if len(c.StoreAllowlist) != 0 {
			return zero, ErrInvalid
		}
		selected = c.OperatorAllowlist
	case TelegramDedicated:
		if len(c.OperatorAllowlist) != 0 {
			return zero, ErrInvalid
		}
		selected = c.StoreAllowlist
	default:
		return zero, ErrInvalid
	}
	if len(selected) == 0 || len(selected) > maxTelegramAllowedUsers {
		return zero, ErrInvalid
	}
	users := make(map[int64]struct{}, len(selected))
	for _, v := range selected {
		if !validTelegramUserID(v) || v == c.BotID {
			return zero, ErrInvalid
		}
		if _, dupe := users[v]; dupe {
			return zero, ErrInvalid
		}
		users[v] = struct{}{}
	}
	p.allowed = append([]int64(nil), selected...)
	return p, nil
}

func validTelegramUserID(v int64) bool { return v > 0 && v <= maxTelegramUserID }

// TopicBinding is the exact single ticket route. The installed workspace
// verifies a forum challenge with the matching bot generation and configured
// chat. Durable storage uniquely reserves the chat/thread pair across projects.
type TopicBinding struct {
	Scope                                            Scope
	Ticket                                           TicketID
	Mode                                             TelegramMode
	Revision, BotID, BotGeneration, ChatID, ThreadID int64
}

func (p TelegramPolicy) Bind(scope Scope, ticket TicketID, thread int64) (TopicBinding, error) {
	if (p.mode != TelegramGlobal && p.mode != TelegramDedicated) || p.project != scope.project ||
		!scope.valid() || !validKey16(ticket.value) || thread <= 1 || thread > maxTelegramThreadID {
		return TopicBinding{}, ErrAccess
	}
	return TopicBinding{scope, ticket, p.mode, p.revision, p.botID, p.botGeneration, p.chatID, thread}, nil
}

type ForumIntent string

const (
	ForumText ForumIntent = "text"
	ForumInfo ForumIntent = "info"
)

// VerifiedForumMessage is a reduced edge event, not the Telegram Update DTO.
// The eventual edge MUST verify webhook secret/identity first. It must admit
// a regular, non-edited message update on the selected scoped bot only. A
// missing author, an anonymous chat, or a channel acting as sender is never an
// allowlisted human. UpdateID is for a durable bot-generation replay fence.
type VerifiedForumMessage struct {
	BotID, BotGeneration, ChatID, ThreadID, SenderID, UpdateID, MessageID int64
	IsForumSupergroup, IsTopicMessage                                     bool
	IsBot, HasSenderChat, IsForwarded                                     bool
	Intent                                                                ForumIntent
	Text                                                                  string
}

type AuthorizedForumMessage struct {
	Scope  Scope
	Ticket TicketID
	Intent ForumIntent
	Text   string
}

func (b TopicBinding) Authorize(current TelegramPolicy, m VerifiedForumMessage) (AuthorizedForumMessage, error) {
	var zero AuthorizedForumMessage
	exact, err := current.Bind(b.Scope, b.Ticket, b.ThreadID)
	if err != nil || exact != b || m.BotID != b.BotID || m.BotGeneration != b.BotGeneration || m.ChatID != b.ChatID ||
		m.ThreadID != b.ThreadID || !m.IsForumSupergroup || !m.IsTopicMessage || m.UpdateID <= 0 || m.MessageID <= 0 ||
		m.HasSenderChat || m.IsBot || m.IsForwarded || !validTelegramUserID(m.SenderID) {
		return zero, ErrAccess
	}
	allow := false
	for _, person := range current.allowed {
		if person == m.SenderID {
			allow = true
			break
		}
	}
	if !allow {
		return zero, ErrAccess
	}
	switch m.Intent {
	case ForumText:
		body, ok := plainText(m.Text)
		if !ok || strings.HasPrefix(body, "/") {
			return zero, ErrInvalid
		}
		return AuthorizedForumMessage{b.Scope, b.Ticket, ForumText, body}, nil
	case ForumInfo:
		// The current allowlist grants only a reply to this ticket. No /info
		// authority is enrolled, even for a valid human on the exact topic.
		return zero, ErrAccess
	default:
		return zero, ErrInvalid
	}
}
