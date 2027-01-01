package orderhttp

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/owner"
)

var demoKey = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
var errDemoLimit = errors.New("demo issuance limit")
var errDemoTerms = errors.New("demo terms changed")

type guestInvoice struct {
	ID                 string     `json:"id"`
	Created            time.Time  `json:"created_at"`
	Method             string     `json:"method"`
	USD                string     `json:"amount_usd"`
	Amount             string     `json:"amount"`
	Address            string     `json:"address"`
	Memo               string     `json:"memo,omitempty"`
	Status             string     `json:"status"`
	URL                string     `json:"checkout_url"`
	Expires            time.Time  `json:"expires_at"`
	Recipient          string     `json:"recipient"`
	RecipientRef       string     `json:"recipient_ref"`
	TxHash             *string    `json:"tx_hash,omitempty"`
	IncludedAt         *time.Time `json:"included_at,omitempty"`
	LastEligibleHeight *int64     `json:"last_eligible_height,omitempty"`
}

// Bind the public projection to the guest and the original recipient.
// Owner project IDs never leave the service, even for a renamed store.
func (d *guestAPI) recipientRef(guest, project, name string) string {
	if project == "" || name == "" {
		return ""
	}
	return "prj_" + d.digest("guest-recipient", guest+"\x00"+project+"\x00"+name)[:32]
}

// Read only the guest's committed orders, including saved destinations after
// rotation. Bitcoin/Litecoin expiry follows the block window, not a wall timer.
var guestInvoices = `
WITH projects AS (
 SELECT DISTINCT project_id AS id FROM huetix_coss.demo_orders WHERE guest=$1
)
SELECT d.method,d.amount_usd::text,d.address,d.recipient,d.project_id,i.trade,i.created_at,i.expires_at,
 trim_scale(i.amount)::text,i.memo,i.state,i.address,i.version=d.callback_version,i.method,i.price_usd=d.amount_usd,
 i.tx_hash,i.included_at,i.last_eligible_height
FROM huetix_coss.demo_orders d
LEFT JOIN LATERAL(
 SELECT o.trade_id trade,o.created_at,o.expires_at,
 CASE o.method WHEN 'usdt.bep20' THEN o.payable_usdt WHEN 'usdc.bep20' THEN o.usdc_payable_amount
 WHEN 'bsc.bnb' THEN o.bnb_payable_amount WHEN 'ton.gram' THEN o.ton_payable_amount
 WHEN 'usdt.ton' THEN o.ton_payable_amount WHEN 'usdt.trc20' THEN o.tron_amount WHEN 'tron.trx' THEN o.tron_amount
 WHEN 'ethereum.eth' THEN o.eth_amount WHEN 'usdt.erc20' THEN o.eth_amount WHEN 'usdc.erc20' THEN o.eth_amount END amount,
 coalesce(o.ton_memo,'') memo,CASE WHEN o.status='paid' THEN 'paid'
 WHEN o.status='waiting' AND o.expires_at>statement_timestamp() THEN 'pending' ELSE 'expired' END state,
 coalesce(o.ton_friendly,o.tron_recipient_base58,o.eth_recipient_display,o.recipient) address,
 o.callback_version AS version,o.method,o.price_usd,
 CASE
 WHEN o.method IN ('usdt.bep20','usdc.bep20') THEN effect.tx_hash
 WHEN o.method='bsc.bnb' THEN effect.bnb_tx_hash
 WHEN o.method IN ('ton.gram','usdt.ton') THEN encode(effect.ton_tx_hash,'hex')
 WHEN o.method IN ('usdt.trc20','tron.trx') THEN effect.tron_tx_id
 WHEN o.method IN ('usdt.erc20','usdc.erc20') THEN effect.eth_tx_id
 WHEN o.method='ethereum.eth' THEN coalesce(effect.eth_native_tx_id,effect.eth_delegated_tx_id)
 END AS tx_hash,
 CASE WHEN o.status='paid' THEN ` + owner.BookedTimeInstalledSQL() + ` END AS included_at,
 NULL::bigint AS last_eligible_height
 FROM huetix_m0.orders o
 LEFT JOIN huetix_m0.payment_effects effect
 ON o.status='paid' AND (effect.project_id,effect.trade_id)=(o.project_id,o.trade_id)
 WHERE (o.project_id,o.external_order_id)=(d.project_id,d.external_id)
 UNION ALL
 SELECT u.trade_id,u.created_at,u.expires_at,u.atoms/100000000.00000000,''::text,
 CASE WHEN b.event_id IS NOT NULL THEN 'paid' WHEN c.height>=u.last_eligible_height AND NOT EXISTS(
  SELECT FROM huetix_utxo.observations v WHERE v.trade_id=u.trade_id AND v.height>u.after_height AND v.height<=u.last_eligible_height)
 THEN 'expired' ELSE 'pending' END,u.address,u.callback_version,u.method,u.price_usd,
 b.txid,obs.block_time,u.last_eligible_height
 FROM huetix_utxo.invoices u LEFT JOIN huetix_utxo.cursor c ON c.network=u.network
 LEFT JOIN huetix_utxo.callback_outbox b ON b.trade_id=u.trade_id AND b.project_id=u.project_id
 LEFT JOIN huetix_utxo.observations obs ON
 (obs.network,obs.txid,obs.vout,obs.trade_id)=(b.network,b.txid,b.vout,b.trade_id)
 AND obs.height>u.after_height AND obs.height<=u.last_eligible_height AND obs.block_time<=b.paid_at
 WHERE (u.project_id,u.external_order_id)=(d.project_id,d.external_id)
) i ON true
WHERE d.guest=$1 AND ($2='' OR d.request_id=$2)
ORDER BY d.created_at DESC LIMIT 4`

func (d *guestAPI) invoices(ctx context.Context, guest, key string) ([]guestInvoice, error) {
	rows, err := d.db.QueryContext(ctx, guestInvoices, guest, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []guestInvoice{}
	for rows.Next() {
		var v guestInvoice
		var address, method, project string
		var version bool
		var matches bool
		if err = rows.Scan(&v.Method, &v.USD, &v.Address, &v.Recipient, &project, &v.ID, &v.Created, &v.Expires, &v.Amount, &v.Memo, &v.Status, &address, &version, &method, &matches, &v.TxHash, &v.IncludedAt, &v.LastEligibleHeight); err != nil {
			return nil, err
		}
		v.RecipientRef = d.recipientRef(guest, project, v.Recipient)
		if v.RecipientRef == "" || !validTradeID(v.ID) || !validUSD(v.USD) || !matches || v.Address != address || v.Method != method || !version {
			return nil, errDemoTerms
		}
		v.USD = payLinkUSD(v.USD)
		v.URL = d.h.config.CheckoutOrigin + checkoutPrefix + v.ID
		result = append(result, v)
	}
	return result, rows.Err()
}

func (d *guestAPI) policy(ctx context.Context) (owner.DemoPolicy, string, error) {
	tx, err := d.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return owner.DemoPolicy{}, "", err
	}
	defer tx.Rollback()
	p, name, err := owner.LiveDemo(ctx, tx, d.username, false)
	if err != nil {
		return p, name, err
	}
	if err = tx.Commit(); err != nil {
		return owner.DemoPolicy{}, "", err
	}
	return p, name, nil
}

func (d *guestAPI) available(ctx context.Context, configured []owner.DemoMethod) ([]owner.DemoMethod, error) {
	if len(configured) == 0 {
		return nil, nil
	}
	var methods []string
	for _, m := range configured {
		methods = append(methods, m.Method)
	}
	available, err := d.h.AvailablePayLinkMethods(ctx, methods)
	return slices.DeleteFunc(slices.Clone(configured), func(m owner.DemoMethod) bool { return !slices.Contains(available, m.Method) }), err
}

func (d *guestAPI) methods(ctx context.Context) (owner.DemoPolicy, string, error) {
	p, name, err := d.policy(ctx)
	if err == nil {
		p.Methods, err = d.available(ctx, p.Methods)
	}
	return p, name, err
}

func (d *guestAPI) list(c *gin.Context) {
	ctx := c.Request.Context()
	guest := d.digest("guest", guestToken(c.Request))
	rows, err := d.invoices(ctx, guest, "")
	if err != nil {
		demoUnavailable(c)
		return
	}
	p, name, err := d.policy(ctx)
	if err != nil {
		demoUnavailable(c)
		return
	}
	available, err := d.available(ctx, p.Methods)
	if err != nil {
		demoUnavailable(c)
		return
	}
	methods := []gin.H{}
	for _, m := range available {
		methods = append(methods, gin.H{"method": m.Method, "min_usd": m.MinUSD, "max_usd": m.MaxUSD})
	}
	ref := d.recipientRef(guest, p.Project, name)
	if name == "" && len(rows) > 0 {
		ref = rows[0].RecipientRef
		name = rows[0].Recipient
	}
	examples := make([]gin.H, 0, len(p.Methods))
	for _, m := range p.Methods {
		examples = append(examples, gin.H{"method": m.Method, "address": m.Address})
	}
	rate := ""
	if len(available) > 0 || len(rows) > 0 {
		rate = d.displayUSDTRate()
	}
	c.JSON(200, gin.H{"recipient": name, "recipient_ref": ref, "methods": methods, "invoices": rows, "checkout_origin": d.h.config.CheckoutOrigin, "example_receivers": examples, "usdt_rate": rate})
}

// The policy row serializes quotas across installations' gateway processes.
// The issuing transaction already holds the project lock. Preflights roll
// back this insert. Successful payments and guest session cleanup are separate.
const guestQuota = `
SELECT count(*) FILTER(WHERE guest=$1 AND created_at>clock_timestamp()-interval '1 hour')<3
 AND count(*) FILTER(WHERE peer=$2 AND created_at>clock_timestamp()-interval '1 hour')<8
 AND count(*) FILTER(WHERE created_at>clock_timestamp()-interval '1 hour')<60
FROM huetix_coss.demo_orders WHERE created_at>clock_timestamp()-interval '1 hour'`

const guestOutstanding = `
WITH pending AS (
 SELECT d.guest FROM huetix_coss.demo_orders d JOIN huetix_m0.orders o
 ON (o.project_id,o.external_order_id)=(d.project_id,d.external_id)
 WHERE o.status='waiting' AND o.expires_at>clock_timestamp()
 UNION ALL
 SELECT d.guest FROM huetix_coss.demo_orders d JOIN huetix_utxo.invoices u
 ON (u.project_id,u.external_order_id)=(d.project_id,d.external_id)
 LEFT JOIN huetix_utxo.cursor c ON c.network=u.network
 WHERE NOT EXISTS(SELECT FROM huetix_utxo.callback_outbox b WHERE b.trade_id=u.trade_id)
 AND (c.height IS NULL OR c.height<u.last_eligible_height OR EXISTS(
 SELECT FROM huetix_utxo.observations v WHERE v.trade_id=u.trade_id AND v.height>u.after_height AND v.height<=u.last_eligible_height)))
SELECT count(*)<20 AND count(*) FILTER(WHERE guest=$1)=0 FROM pending`

func (d *guestAPI) create(c *gin.Context) {
	values, ok := stringFieldsOptional(c, 512, []string{"method", "amount_usd", "idempotency_key"}, []string{"recipient_ref"})
	pin := values["recipient_ref"]
	key, method, raw := values["idempotency_key"], values["method"], values["amount_usd"]
	if !ok || !validUSD(raw) || !demoKey.MatchString(key) {
		demoFail(c, 400, "invalid_request")
		return
	}
	amount := payLinkUSD(raw)
	ctx := c.Request.Context()
	guest, peer := d.digest("guest", guestToken(c.Request)), d.peer(c.Request)
	if peer == "" {
		demoFail(c, 403, "forbidden")
		return
	}
	replay := func() bool {
		rows, err := d.invoices(ctx, guest, key)
		if err != nil || len(rows) > 1 {
			demoUnavailable(c)
			return true
		}
		if len(rows) == 0 {
			return false
		}
		if rows[0].Method != method || rows[0].USD != amount || pin != "" && rows[0].RecipientRef != pin {
			demoFail(c, 409, "conflict")
			return true
		}
		c.JSON(200, rows[0])
		return true
	}
	if replay() {
		return
	}
	policy, name, err := d.methods(ctx)
	if err != nil {
		demoUnavailable(c)
		return
	}
	idx := slices.IndexFunc(policy.Methods, func(m owner.DemoMethod) bool { return m.Method == method })
	if idx < 0 || !policy.Methods[idx].Allows(amount) {
		demoFail(c, 403, "not_allowed")
		return
	}
	// Pre-upgrade drafts can recover a committed order but cannot issue
	// against a different recipient after an operator changes the policy.
	if pin == "" || pin != d.recipientRef(guest, policy.Project, name) {
		demoFail(c, 409, "terms_changed")
		return
	}
	ref := "demo:" + d.digest("order", guest+"/"+key)
	intent := orderstore.Intent{ExternalOrderID: ref, PriceUSD: amount}
	var granted *sql.Tx
	trade, issueErr := d.h.issuePayLink(ctx, policy.Project, method, intent, func(ctx context.Context, tx *sql.Tx, project string) error {
		if tx == nil || project != policy.Project {
			return errDemoTerms
		}
		p, recipient, err := owner.LiveDemo(ctx, tx, d.username, true)
		if err != nil {
			return err
		}
		m := policy.Methods[idx]
		if !p.Enabled || p.Project != project || pin != d.recipientRef(guest, project, recipient) || p.Revision != policy.Revision || !slices.Contains(p.Methods, m) {
			return errDemoTerms
		}
		var id string
		if err = tx.QueryRowContext(ctx, `SELECT digest FROM huetix_coss.demo_sessions WHERE digest=$1 AND expires_at>clock_timestamp() FOR SHARE`, guest).Scan(&id); err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			return errDemoTerms
		}
		// BTC and LTC check again after the invoice INSERT. Recheck the
		// session and pins above, then reuse exactly this transaction's reservation.
		// A rolled-back preflight is a different transaction and gets no exemption.
		if granted == tx {
			return nil
		}
		var allowed bool
		if err = tx.QueryRowContext(ctx, guestQuota, guest, peer).Scan(&allowed); err != nil {
			return err
		}
		if !allowed {
			return errDemoLimit
		}
		if err = tx.QueryRowContext(ctx, guestOutstanding, guest).Scan(&allowed); err != nil {
			return err
		}
		if !allowed {
			return errDemoLimit
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO huetix_coss.demo_orders
   (external_id,project_id,guest,peer,request_id,method,amount_usd,address,recipient,callback_version)
   VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING external_id`,
			ref, project, guest, peer, key, method, amount, m.Address, recipient, m.Version).Scan(&id)
		if err == nil {
			granted = tx
		}
		return err
	})
	// Reconcile concurrent identical requests and uncertain COMMIT against the
	// saved grant. A different guest cannot address it even with the same UUID.
	if issueErr != nil {
		if replay() {
			return
		}
		switch {
		case errors.Is(issueErr, errDemoLimit):
			demoFail(c, 429, "limit")
		case errors.Is(issueErr, errDemoTerms):
			demoFail(c, 409, "terms_changed")
		case errors.Is(issueErr, orderstore.ErrPaymentNotReady):
			demoFail(c, 503, "payment_not_ready")
		default:
			demoUnavailable(c)
		}
		return
	}
	rows, err := d.invoices(ctx, guest, key)
	if err != nil || len(rows) != 1 || rows[0].ID != trade || rows[0].Method != method || rows[0].USD != amount || rows[0].RecipientRef != pin {
		demoUnavailable(c)
		return
	}
	c.JSON(201, rows[0])
}
