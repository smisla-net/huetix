// Package telegrammanage defines v1 project command grants for the optional
// Telegram receiver. Outgoing notification routes have separate settings.
package telegrammanage

import "regexp"

type PermissionMask uint8

const (
	PermitOrdersRead    PermissionMask = 1 << 0
	PermitMetricsRead   PermissionMask = 1 << 1
	PermitInvoiceCreate PermissionMask = 1 << 2
	knownPermissions                   = PermitOrdersRead | PermitMetricsRead | PermitInvoiceCreate
)

type Action string

const (
	OrdersRead    Action = "orders.read"
	MetricsRead   Action = "metrics.read"
	InvoiceCreate Action = "invoice.create"
)

type UserID int64
type BotID int64

// Installation is an opaque server-resolved key, not a chat, URL or username.
type ProjectScope struct {
	Installation string
	ProjectID    string
}

type UpdateContext string

const (
	PrivateUserMessage  UpdateContext = "private_user_message"
	PrivateUserCallback UpdateContext = "private_user_callback"
	// Only a Telegram sender-chat search with confirmed private contact.
	// This context never authorizes a mutation or a metrics read.
	PrivateInlineSearch UpdateContext = "private_inline_search"
)

// Request is constructed by the trusted command adapter, never decoded as
// authority from Telegram text, callback data, a notification or a client
// claim. Set Authenticated only for the bound receiver; the private context
// must attest a direct human sender (no sender_chat, forwards, business or
// unrelated via-bot messages). The inline adapter can resolve read-only
// orders for a confirmed sender. No generic inline query is a command.
// Expected versions come from the server's command binding.
// ReceiverGeneration comes from the authenticated receiver, not the button.
type Request struct {
	Scope                 ProjectScope
	User                  UserID
	Bot                   BotID
	Context               UpdateContext
	Authenticated         bool
	Action                Action
	ReceiverGeneration    int64
	ExpectedGrantRevision int64
	ExpectedBotAuthEpoch  int64
}

type BotScope string

const SharedManagement BotScope = "shared_management"

type BotBinding struct {
	Installation         string
	Bot                  BotID
	Scope                BotScope
	Active               bool
	CredentialGeneration int64
	AuthorizationEpoch   int64
}

type ProjectState struct {
	Scope  ProjectScope
	Active bool
}

type Grant struct {
	Scope       ProjectScope
	User        UserID
	Active      bool
	Permissions PermissionMask
	Revision    int64
}

// PrivateContact records a trusted, direct /start for this interactive bot.
// An outgoing message, destination verification or manual grant is not /start.
type PrivateContact struct {
	Installation string
	User         UserID
	Bot          BotID
	BotAuthEpoch int64
	Confirmed    bool
}

type Current struct {
	Bot     BotBinding
	Project ProjectState
	Grant   Grant
	Contact PrivateContact
}

// Matches the stock project ID namespace; there is no normalization/fallback.
var projectID = regexp.MustCompile("^prj_[0-9a-f]{32}$")

func validTelegramID(id int64) bool {
	return id > 0 && id < 1<<52
}

func permission(action Action) PermissionMask {
	switch action {
	case OrdersRead:
		return PermitOrdersRead
	case MetricsRead:
		return PermitMetricsRead
	case InvoiceCreate:
		return PermitInvoiceCreate
	default:
		return 0
	}
}

// Allows checks an explicit grant on the current project for one action. The
// caller must load current bot/project/grant together for every operation;
// an earlier positive decision or a menu render is not authorization later.
// A write requires this check again in its owning transaction. A credential
// rotation fences the receiver, not the independent project grant or contact.
// Outgoing bot/recipient settings never carry command rights.
func Allows(r Request, c Current) bool {
	want := permission(r.Action)
	return want != 0 && r.Authenticated &&
		(r.Context == PrivateUserMessage || r.Context == PrivateUserCallback ||
			r.Context == PrivateInlineSearch && r.Action == OrdersRead) &&
		validTelegramID(int64(r.User)) && validTelegramID(int64(r.Bot)) &&
		r.Scope.Installation != "" && projectID.MatchString(r.Scope.ProjectID) &&
		c.Bot.Active && c.Bot.Scope == SharedManagement && c.Bot.Installation == r.Scope.Installation &&
		c.Bot.Bot == r.Bot && c.Bot.CredentialGeneration > 0 && c.Bot.CredentialGeneration == r.ReceiverGeneration &&
		c.Bot.AuthorizationEpoch > 0 && c.Bot.AuthorizationEpoch == r.ExpectedBotAuthEpoch &&
		c.Contact.Confirmed && c.Contact.Installation == r.Scope.Installation && c.Contact.User == r.User &&
		c.Contact.Bot == r.Bot && c.Contact.BotAuthEpoch == c.Bot.AuthorizationEpoch &&
		c.Project.Active && c.Project.Scope == r.Scope &&
		c.Grant.Active && c.Grant.Scope == r.Scope && c.Grant.User == r.User &&
		c.Grant.Revision > 0 && c.Grant.Revision == r.ExpectedGrantRevision &&
		c.Grant.Permissions&^knownPermissions == 0 && c.Grant.Permissions&want == want
}
