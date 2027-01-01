package telegrammanage

import "testing"

func fixture() (Request, Current) {
	scope := ProjectScope{"install-a", "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
	req := Request{
		Scope: scope, User: UserID(1<<40 + 21), Bot: BotID(1<<40 + 50),
		Context: PrivateUserMessage, Authenticated: true, Action: OrdersRead,
		ReceiverGeneration: 3, ExpectedGrantRevision: 7, ExpectedBotAuthEpoch: 4,
	}
	cur := Current{
		Bot:     BotBinding{Installation: scope.Installation, Bot: req.Bot, Scope: SharedManagement, Active: true, CredentialGeneration: 3, AuthorizationEpoch: 4},
		Project: ProjectState{Scope: scope, Active: true},
		Grant:   Grant{Scope: scope, User: req.User, Active: true, Permissions: PermitOrdersRead, Revision: 7},
		Contact: PrivateContact{Installation: scope.Installation, User: req.User, Bot: req.Bot, BotAuthEpoch: 4, Confirmed: true},
	}
	return req, cur
}

func TestProjectGrantsDoNotInheritBetweenProjectsOrActions(t *testing.T) {
	req, a := fixture()
	if !Allows(req, a) {
		t.Fatal("explicit current A grant refused")
	}
	req.Scope.ProjectID = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if Allows(req, a) {
		t.Fatal("an A grant authorized an action on B")
	}
	b := a
	b.Project.Scope = req.Scope
	if Allows(req, b) {
		t.Fatal("correct B project reused the A grant")
	}
	b.Grant.Scope = req.Scope
	b.Grant.Permissions = PermitMetricsRead
	if Allows(req, b) {
		t.Fatal("B statistics grant implied order access")
	}
	req.Action = MetricsRead
	req.Context = PrivateUserCallback
	if !Allows(req, b) {
		t.Fatal("explicit current B statistics grant refused")
	}
	req.Action = InvoiceCreate
	if Allows(req, b) {
		t.Fatal("any B read grant implied payment-link creation")
	}
	b.Grant.Permissions = PermitInvoiceCreate
	if !Allows(req, b) {
		t.Fatal("explicit B link-creation grant refused")
	}
	req.Action = MetricsRead
	if Allows(req, b) {
		t.Fatal("B link-creation grant implied statistics access")
	}
}

func TestRevokeAndVersionChangesRejectPreviouslyBoundActions(t *testing.T) {
	req, current := fixture()
	req.Context = PrivateUserCallback
	current.Grant.Active = false
	if Allows(req, current) {
		t.Fatal("revoked grant stayed usable through an older menu")
	}
	current.Grant.Active = true
	current.Grant.Revision++
	if Allows(req, current) {
		t.Fatal("a re-grant resurrected an old button")
	}
	req.ExpectedGrantRevision = current.Grant.Revision
	current.Bot.AuthorizationEpoch++
	current.Contact.BotAuthEpoch = current.Bot.AuthorizationEpoch
	if Allows(req, current) {
		t.Fatal("renewed contact resurrected a button bound to the old bot authority")
	}
	req.ExpectedBotAuthEpoch = current.Bot.AuthorizationEpoch
	current.Contact.BotAuthEpoch--
	if Allows(req, current) {
		t.Fatal("an older private contact was accepted under a new epoch")
	}
	current.Contact.BotAuthEpoch = current.Bot.AuthorizationEpoch
	if !Allows(req, current) {
		t.Fatal("the exact current grant/bot bindings failed after reauthorization")
	}
}

func TestCredentialRotationFencesReceiverWithoutRegrant(t *testing.T) {
	req, cur := fixture()
	cur.Bot.CredentialGeneration++
	if Allows(req, cur) {
		t.Fatal("old same-bot receiver generation accepted")
	}
	req.ReceiverGeneration = cur.Bot.CredentialGeneration
	if !Allows(req, cur) {
		t.Fatal("same-ID credential rotation changed the grant or private contact")
	}
	cur.Bot.Bot++
	cur.Bot.AuthorizationEpoch++
	req.Bot, req.ExpectedBotAuthEpoch = cur.Bot.Bot, cur.Bot.AuthorizationEpoch
	if Allows(req, cur) {
		t.Fatal("the replacement bot inherited private contact from the previous bot")
	}
	cur.Contact.Bot, cur.Contact.BotAuthEpoch = cur.Bot.Bot, cur.Bot.AuthorizationEpoch
	if !Allows(req, cur) {
		t.Fatal("preserved grant was unusable after the replacement's own private start")
	}
}

func TestImplicitUnsupportedAndMalformedAuthorityDenied(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Request, *Current)
	}{
		{"no grant", func(_ *Request, c *Current) { c.Grant = Grant{} }},
		{"absent private start", func(_ *Request, c *Current) { c.Contact = PrivateContact{} }},
		{"foreign private contact", func(_ *Request, c *Current) { c.Contact.User++ }},
		{"zero receiver generation", func(r *Request, c *Current) { r.ReceiverGeneration, c.Bot.CredentialGeneration = 0, 0 }},
		{"missing installation", func(r *Request, c *Current) {
			r.Scope.Installation, c.Bot.Installation, c.Contact.Installation = "", "", ""
			c.Project.Scope, c.Grant.Scope = r.Scope, r.Scope
		}},
		{"disabled project", func(_ *Request, c *Current) { c.Project.Active = false }},
		{"inactive bot", func(_ *Request, c *Current) { c.Bot.Active = false }},
		{"project notification bot", func(_ *Request, c *Current) { c.Bot.Scope = "project" }},
		{"operator notification bot", func(_ *Request, c *Current) { c.Bot.Scope = "operator" }},
		{"global destination is not a command binding", func(_ *Request, c *Current) { c.Bot.Scope = "global" }},
		{"different bot", func(_ *Request, c *Current) { c.Bot.Bot++ }},
		{"different sender", func(r *Request, _ *Current) { r.User++ }},
		{"different installation", func(r *Request, _ *Current) { r.Scope.Installation = "install-b" }},
		{"same project id on a foreign installation", func(_ *Request, c *Current) { c.Project.Scope.Installation = "install-b" }},
		{"unauthenticated receiver", func(r *Request, _ *Current) { r.Authenticated = false }},
		{"forwarded", func(r *Request, _ *Current) { r.Context = "forwarded" }},
		{"group", func(r *Request, _ *Current) { r.Context = "group" }},
		{"inline", func(r *Request, _ *Current) { r.Context = "inline" }},
		{"anonymous", func(r *Request, _ *Current) { r.Context = "anonymous" }},
		{"missing context", func(r *Request, _ *Current) { r.Context = "" }},
		{"notification event", func(r *Request, _ *Current) { r.Action = "invoice.created" }},
		{"support action", func(r *Request, _ *Current) { r.Action = "support.reply" }},
		{"combined actions", func(r *Request, _ *Current) { r.Action = "orders.read,metrics.read" }},
		{"unknown mask bit", func(_ *Request, c *Current) { c.Grant.Permissions |= 1 << 3 }},
		{"zero mask", func(_ *Request, c *Current) { c.Grant.Permissions = 0 }},
		{"zero grant revision", func(r *Request, c *Current) { r.ExpectedGrantRevision, c.Grant.Revision = 0, 0 }},
		{"zero bot epoch", func(r *Request, c *Current) { r.ExpectedBotAuthEpoch, c.Bot.AuthorizationEpoch = 0, 0 }},
		{"no actor", func(r *Request, c *Current) { r.User, c.Grant.User = 0, 0 }},
		{"chat id in place of user", func(r *Request, c *Current) { r.User, c.Grant.User = -100000000001, -100000000001 }},
		{"oversized user id", func(r *Request, c *Current) { r.User, c.Grant.User = 1<<52, 1<<52 }},
		{"oversized bot id", func(r *Request, c *Current) { r.Bot, c.Bot.Bot = 1<<52, 1<<52 }},
		{"noncanonical project id", func(r *Request, c *Current) {
			r.Scope.ProjectID = "prj_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
			c.Project.Scope, c.Grant.Scope = r.Scope, r.Scope
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, cur := fixture()
			tt.change(&req, &cur)
			if Allows(req, cur) {
				t.Fatal("non-authorizing context allowed")
			}
		})
	}
}
