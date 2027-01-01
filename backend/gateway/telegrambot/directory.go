package telegrambot

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/telegrammanage"
	"github.com/smisla-net/huetix/backend/gateway/telegrammanage/dialog"
	"github.com/smisla-net/huetix/backend/gateway/telegrammanage/grantstore"
	"github.com/shopspring/decimal"
)

// A directory belongs to one authenticated update. Only the server-side
// subject established by Projects can use the corresponding projections.
type directory struct {
	runtime  *Runtime
	cfg      config
	user     int64
	projects map[string]dialog.Project
}

// The stock list function checks exact owner and project. A cursor just below
// the target ID and equality on the returned row avoid enumerating other staff.
const projectGrants = `SELECT p.id,p.name,g.revision,g.permission_mask
 FROM huetix_m0.projects p CROSS JOIN LATERAL
 huetix_telegram_manage.list_project_grants(p.id,$1::text,$2::bigint-1,1) g
 WHERE p.owner_username=$1 AND g.telegram_user_id=$2 AND g.permission_mask<>0`

func (d *directory) Projects(ctx context.Context, tx *sql.Tx, user int64) ([]dialog.Project, error) {
	if user <= 0 || user >= 1<<52 || d.user != 0 && d.user != user {
		return nil, ErrUnauthorized
	}
	if err := grantstore.QualifyCommandReadV1(ctx, tx); err != nil {
		return nil, ErrUnavailable
	}
	rows, err := tx.QueryContext(ctx, projectGrants+" ORDER BY p.id", d.runtime.owner, user)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer rows.Close()
	d.user = user
	d.projects = make(map[string]dialog.Project)
	var result []dialog.Project
	for rows.Next() {
		var p dialog.Project
		if rows.Scan(&p.ID, &p.Name, &p.Revision, &p.Mask) != nil || p.Revision <= 0 || p.Mask == 0 || p.Mask > 7 {
			return nil, ErrUnavailable
		}
		d.projects[p.ID] = p
		result = append(result, p)
	}
	if rows.Err() != nil {
		return nil, ErrUnavailable
	}
	return result, nil
}
func (d *directory) permitted(ctx context.Context, tx *sql.Tx, id string, action telegrammanage.Action) bool {
	p, ok := d.projects[id]
	if !ok {
		return false
	}
	return d.authorized(ctx, tx, p, action, telegrammanage.PrivateUserMessage)
}

func (d *directory) authorized(ctx context.Context, tx *sql.Tx, p dialog.Project, action telegrammanage.Action, source telegrammanage.UpdateContext) bool {
	id := p.ID
	var rev int64
	var mask telegrammanage.PermissionMask
	err := tx.QueryRowContext(ctx, `SELECT g.revision,g.permission_mask FROM huetix_m0.projects p CROSS JOIN LATERAL
 huetix_telegram_manage.list_project_grants(p.id,$1::text,$2::bigint-1,1) g
 WHERE p.owner_username=$1 AND g.telegram_user_id=$2 AND p.id=$3`, d.runtime.owner, d.user, id).Scan(&rev, &mask)
	if err != nil {
		return false
	}
	scope := telegrammanage.ProjectScope{Installation: d.runtime.origin, ProjectID: id}
	user, bot := telegrammanage.UserID(d.user), telegrammanage.BotID(d.cfg.bot)
	r := telegrammanage.Request{Scope: scope, User: user, Bot: bot, Context: source, Authenticated: true, Action: action, ReceiverGeneration: d.cfg.gen, ExpectedGrantRevision: p.Revision, ExpectedBotAuthEpoch: d.cfg.epoch}
	if action == telegrammanage.InvoiceCreate {
		r.Context = telegrammanage.PrivateUserCallback
	}
	cur := telegrammanage.Current{
		Bot:     telegrammanage.BotBinding{Installation: scope.Installation, Bot: bot, Scope: telegrammanage.SharedManagement, Active: d.cfg.state == "ready", CredentialGeneration: d.cfg.gen, AuthorizationEpoch: d.cfg.epoch},
		Project: telegrammanage.ProjectState{Scope: scope, Active: true},
		Grant:   telegrammanage.Grant{Scope: scope, User: user, Active: mask != 0, Permissions: mask, Revision: rev},
		Contact: telegrammanage.PrivateContact{Installation: scope.Installation, User: user, Bot: bot, BotAuthEpoch: d.cfg.epoch, Confirmed: d.contact(ctx, tx)},
	}
	return telegrammanage.Allows(r, cur)
}

const orderState = `CASE WHEN status='waiting' AND expires_at<=statement_timestamp() THEN 'expired' ELSE status END`
const orderFields = `SELECT trade_id,` + orderState + `,
 CASE WHEN price_usd IS NOT NULL THEN price_usd::text ELSE coalesce(fixed_fiat_terms_v1 #>> '{original_money,decimal}','') END,
 CASE WHEN price_usd IS NOT NULL THEN 'USD' ELSE coalesce(fixed_fiat_terms_v1 #>> '{original_money,currency}','') END,
 created_at FROM huetix_m0.orders WHERE project_id=$1`

func scanOrder(row interface{ Scan(...any) error }) (dialog.Order, error) {
	var o dialog.Order
	err := row.Scan(&o.ID, &o.Status, &o.Amount, &o.Asset, &o.CreatedAt)
	return o, err
}
func (d *directory) Orders(ctx context.Context, tx *sql.Tx, id, search string, offset, limit int) (dialog.OrderPage, error) {
	var page dialog.OrderPage
	if limit < 1 || limit > 50 || offset < 0 || offset > 100000 || !utf8.ValidString(search) || utf8.RuneCountInString(search) > 128 || !d.permitted(ctx, tx, id, telegrammanage.OrdersRead) {
		return page, ErrUnauthorized
	}
	rows, err := tx.QueryContext(ctx, orderFields+` AND ($2::text='' OR strpos(lower(trade_id),lower($2))>0 OR external_order_id=$2)
 ORDER BY created_at DESC,trade_id DESC LIMIT $3 OFFSET $4`, id, search, limit+1, offset)
	return readOrderPage(rows, err, limit)
}

func (d *directory) InlineEnabled() bool { return d.cfg.inline }

func (d *directory) InlineOrders(ctx context.Context, tx *sql.Tx, id, term, status, after string, limit int) (dialog.OrderPage, error) {
	p, ok := d.projects[id]
	if !ok || !d.InlineEnabled() || limit < 1 || limit > 50 || !utf8.ValidString(term) || utf8.RuneCountInString(term) > 128 ||
		status != "" && status != "paid" && status != "waiting" && status != "expired" ||
		!d.authorized(ctx, tx, p, telegrammanage.OrdersRead, telegrammanage.PrivateInlineSearch) {
		return dialog.OrderPage{}, ErrUnauthorized
	}
	// Seek from the last result, not an OFFSET. New orders arriving during
	// scrolling do not move the next page. Never expose external IDs as titles.
	rows, err := tx.QueryContext(ctx, orderFields+`
 AND ($2::text='' OR strpos(lower(trade_id),lower($2))>0 OR strpos(lower(external_order_id),lower($2))>0)
 AND ($3::text='' OR (`+orderState+`)=$3)
 AND ($4::text='' OR (created_at,trade_id)<(SELECT c.created_at,c.trade_id FROM huetix_m0.orders c WHERE c.project_id=$1 AND c.trade_id=$4))
 ORDER BY created_at DESC,trade_id DESC LIMIT $5`, id, term, status, after, limit+1)
	return readOrderPage(rows, err, limit)
}

func readOrderPage(rows *sql.Rows, err error, limit int) (dialog.OrderPage, error) {
	var page dialog.OrderPage
	if err != nil {
		return page, ErrUnavailable
	}
	defer rows.Close()
	for rows.Next() {
		if len(page.Orders) == limit {
			page.HasMore = true
			break
		}
		o, err := scanOrder(rows)
		if err != nil {
			return dialog.OrderPage{}, ErrUnavailable
		}
		page.Orders = append(page.Orders, o)
	}
	return page, rows.Err()
}
func (d *directory) Order(ctx context.Context, tx *sql.Tx, id, trade string) (dialog.Order, error) {
	if !d.permitted(ctx, tx, id, telegrammanage.OrdersRead) {
		return dialog.Order{}, ErrUnauthorized
	}
	return scanOrder(tx.QueryRowContext(ctx, orderFields+" AND trade_id=$2", id, trade))
}
func (d *directory) Metrics(ctx context.Context, tx *sql.Tx, id string, days int) (dialog.Metrics, error) {
	var m dialog.Metrics
	if days != 1 && days != 7 && days != 30 || !d.permitted(ctx, tx, id, telegrammanage.MetricsRead) {
		return m, ErrUnauthorized
	}
	err := tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE state='paid'),count(*) FILTER(WHERE state='waiting'),count(*) FILTER(WHERE state='expired') FROM (SELECT `+orderState+` AS state FROM huetix_m0.orders WHERE project_id=$1 AND created_at>=statement_timestamp()-$2::int*interval '24 hours') q`, id, days).Scan(&m.Total, &m.Paid, &m.Pending, &m.Expired)
	return m, err
}

var intentID = regexp.MustCompile("^[a-f0-9]{32}$")

func (d *directory) CreateLink(ctx context.Context, user int64, project string, rev int64, intent, usd string) (string, error) {
	if user != d.user || rev <= 0 || d.projects[project].Revision != rev || !intentID.MatchString(intent) {
		return "", dialog.ErrInvoiceDenied
	}
	s := d.runtime.orders
	if s == nil {
		return "", dialog.ErrInvoiceUnavailable
	}
	// Stable and server-generated before the user's confirm. A crash after
	// Create but before the dialog commit must resolve the same order.
	external := "tg-" + intent
	auth := func(ctx context.Context, tx *sql.Tx, actual string) error {
		if actual != project || grantstore.QualifyCommandReadV1(ctx, tx) != nil {
			return dialog.ErrInvoiceDenied
		}
		now, err := d.runtime.read(ctx, tx)
		if err != nil || now.rev != d.cfg.rev || now.state != "ready" || now.bot != d.cfg.bot || !d.permitted(ctx, tx, actual, telegrammanage.InvoiceCreate) {
			return dialog.ErrInvoiceDenied
		}
		return nil
	}
	o, _, err := s.CreateAuthorized(ctx, project, orderstore.Intent{ExternalOrderID: external, PriceUSD: usd}, auth)
	if errors.Is(err, dialog.ErrInvoiceDenied) {
		return "", err
	}
	if errors.Is(err, orderstore.ErrCommitUnknown) {
		return "", ErrUnavailable
	}
	if err != nil {
		return "", dialog.ErrInvoiceUnavailable
	}
	return d.link(ctx, o, project, external, usd)
}

func (d *directory) contact(ctx context.Context, tx *sql.Tx) bool {
	var current bool
	return tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM huetix_telegram_bot.dialog_session WHERE bot_id=$1 AND user_id=$2 AND epoch=$3)`, d.cfg.bot, d.user, d.cfg.epoch).Scan(&current) == nil && current
}

// Re-read the complete actor-bound projection after dialog commit, immediately
// before sending private data. A concurrent grant or bot change invalidates
// the entire rendered keyboard, including other projects in the same list.
func (d *directory) current(ctx context.Context) bool {
	if d.user == 0 {
		return true
	} // static help, private ID, inline launcher
	tx, err := d.runtime.db.BeginTx(ctx, nil)
	if err != nil {
		return false
	}
	defer tx.Rollback()
	now, err := d.runtime.read(ctx, tx)
	if err != nil || now.rev != d.cfg.rev || now.bot != d.cfg.bot || now.gen != d.cfg.gen || now.epoch != d.cfg.epoch || now.state != "ready" || !d.contact(ctx, tx) {
		return false
	}
	live := &directory{runtime: d.runtime, cfg: now}
	_, err = live.Projects(ctx, tx, d.user)
	return err == nil && maps.Equal(d.projects, live.projects)
}

func (d *directory) link(ctx context.Context, o orderstore.Order, project, external, usd string) (string, error) {
	saved, err := decimal.NewFromString(o.PriceUSD)
	requested, e := decimal.NewFromString(usd)
	if err != nil || e != nil || !saved.Equal(requested) || o.ProjectID != project || o.ExternalOrderID != external || o.TradeID == "" ||
		o.PaymentURL != d.runtime.orders.CheckoutOrigin+"/pay/checkout/"+o.TradeID || o.Status != "waiting" || !o.ExpiresAt.After(time.Now()) {
		return "", dialog.ErrInvoiceUnavailable
	}
	if !d.current(ctx) {
		return "", dialog.ErrInvoiceDenied
	}
	return o.PaymentURL, nil
}

// ReadLink never allocates an invoice. The opaque ID comes only from the
// private per-user last-confirmation record for this grant and bot epoch.
func (d *directory) ReadLink(ctx context.Context, user int64, project string, rev int64, intent, usd string) (string, error) {
	if d.runtime.orders == nil || user != d.user || rev <= 0 || d.projects[project].Revision != rev || !intentID.MatchString(intent) {
		return "", dialog.ErrInvoiceDenied
	}
	tx, err := d.runtime.db.BeginTx(ctx, nil)
	if err != nil {
		return "", ErrUnavailable
	}
	ok := grantstore.QualifyCommandReadV1(ctx, tx) == nil && d.permitted(ctx, tx, project, telegrammanage.InvoiceCreate)
	tx.Rollback()
	if !ok || !d.current(ctx) {
		return "", dialog.ErrInvoiceDenied
	}
	external := "tg-" + intent
	o, err := d.runtime.orders.Get(ctx, project, external)
	if err != nil {
		return "", dialog.ErrInvoiceUnavailable
	}
	return d.link(ctx, o, project, external, usd)
}
