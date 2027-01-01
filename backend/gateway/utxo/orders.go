package utxo

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/utxoquote"
	"github.com/shopspring/decimal"
)

type Invoice struct {
	CallbackVersion                                                                                     int64 `json:"-"`
	LastHeight, CheckedHeight                                                                           int64
	Project, External, Trade, Network, Method, Address, Script, USD, Rate, TxID, State, Delivery, Issue string
	Created, Expires, Quoted                                                                            time.Time
	Atoms, Base                                                                                         int64
	Depth, Confirmations                                                                                int
}

func amount(n int64) string      { return decimal.New(n, -8).String() }
func (i Invoice) Amount() string { return amount(i.Atoms) }

var priceRE = regexp.MustCompile(`^(0|[1-9][0-9]{0,28})(\.[0-9]{1,2})?$`)

func baseAmount(usd, rate decimal.Decimal) (int64, error) {
	if !usd.IsPositive() || !rate.IsPositive() {
		return 0, orderstore.ErrInvalid
	}
	// Round to the nearest base unit once, with no float or intermediate rounding.
	n := usd.Shift(8).DivRound(rate, 0)
	if n.LessThan(decimal.NewFromInt(1)) || n.GreaterThan(decimal.NewFromInt(8400000000000000)) {
		return 0, orderstore.ErrInvalid
	}
	return n.IntPart(), nil
}

type Authorize func(context.Context, *sql.Tx, string) error

// ExpectedReceiver is a merchant precondition, never a source of routing
// details. A retry compares the saved callback version even after rotation.
type ExpectedReceiver struct {
	ProjectID, Network, Address string
	CallbackVersion             int64
}

func (e ExpectedReceiver) matches(i Invoice) bool {
	return i.Project == e.ProjectID && i.Network == e.Network && i.Address == e.Address && i.CallbackVersion == e.CallbackVersion
}

func (r *Rail) Create(ctx context.Context, project string, intent orderstore.Intent, authorize Authorize) (Invoice, bool, error) {
	return r.create(ctx, project, intent, authorize, nil)
}

// CreateBound refuses a mismatch before any external reservation. The
// project always comes from the authenticated principal, never the request.
func (r *Rail) CreateBound(ctx context.Context, project string, intent orderstore.Intent, authorize Authorize, expected ExpectedReceiver) (Invoice, bool, error) {
	if _, err := r.script(expected.Address); err != nil || expected.Network != r.network ||
		!reservationProject.MatchString(expected.ProjectID) || expected.CallbackVersion <= 0 {
		return Invoice{}, false, orderstore.ErrInvalid
	}
	return r.create(ctx, project, intent, authorize, &expected)
}

func (r *Rail) create(ctx context.Context, project string, intent orderstore.Intent, authorize Authorize, expected *ExpectedReceiver) (Invoice, bool, error) {
	var empty Invoice
	ref := intent.ExternalOrderID
	if authorize == nil || !priceRE.MatchString(intent.PriceUSD) || ref == "" || len(ref) > 128 || strings.TrimSpace(ref) != ref || !utf8.ValidString(ref) || strings.ContainsFunc(ref, unicode.IsControl) {
		return empty, false, orderstore.ErrInvalid
	}
	price, e := decimal.NewFromString(intent.PriceUSD)
	if e != nil || !price.IsPositive() {
		return empty, false, orderstore.ErrInvalid
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return empty, false, orderstore.ErrUnavailable
	}
	defer tx.Rollback()
	var lock string
	if tx.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 FOR UPDATE`, project).Scan(&lock) != nil {
		return empty, false, orderstore.ErrUnavailable
	}
	if err = authorize(ctx, tx, project); err != nil {
		return empty, false, err
	}
	if expected != nil && expected.ProjectID != project {
		return empty, false, orderstore.ErrIntentConflict
	}
	var method, trade string
	err = tx.QueryRowContext(ctx, `SELECT method,trade_id FROM huetix_utxo.identities WHERE project_id=$1 AND external_order_id=$2`, project, ref).Scan(&method, &trade)
	if err == nil {
		if method != r.method {
			return empty, false, orderstore.ErrIntentConflict
		}
		saved, readErr := r.scan(tx.QueryRowContext(ctx, invoiceSQL+" WHERE i.trade_id=$1 AND i.project_id=$2", trade, project))
		if readErr != nil || saved.External != ref {
			return empty, false, orderstore.ErrUnavailable
		}
		if saved.USD != price.String() || expected != nil && !expected.matches(saved) {
			return empty, false, orderstore.ErrIntentConflict
		}
		return saved, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return empty, false, orderstore.ErrUnavailable
	}
	if !r.issue || r.source == nil || r.hold.Load() {
		return empty, false, orderstore.ErrPaymentNotReady
	}
	// A fresh completed scan is required. Do not hold a project/DB lock across
	// any provider call. Serialize the new lower bound with the scanner commit.
	var height int64
	var script, addr, rateText string
	var low, high, version int64
	// Both checks use exactly the same price and observation. Only the
	// dedicated Workspace schema uses a market snapshot in place of manual rates.
	reading, writing := "huetix_utxo.policy", "huetix_utxo.policy"
	extraColumn, extraValue := "", ""
	lookup := []any{project, r.network}
	var market []any
	if r.Automatic() {
		q := r.currentMarket(time.Now())
		if q == nil {
			return empty, false, orderstore.ErrPaymentNotReady
		}
		reading = `(SELECT a.*, $3::numeric AS rate_usd, $4::timestamptz AS observed_at,
           $5::timestamptz AS valid_until FROM huetix_utxo.auto_policy a)`
		writing = `(SELECT a.*, $10::numeric AS rate_usd, $13::timestamptz AS observed_at,
           $14::timestamptz AS valid_until FROM huetix_utxo.auto_policy a)`
		extraColumn, extraValue = ",market_source", ",$15"
		deadline := q.ObservedAt.Add(utxoquote.MaxAge)
		lookup = append(lookup, q.RateUSDPerAsset, q.ObservedAt, deadline)
		market = []any{q.ObservedAt, deadline, q.SourceVersion}
	}
	err = tx.QueryRowContext(ctx, `SELECT c.height,p.script,p.address,p.rate_usd::text,p.minimum,p.maximum,p.callback_version
 FROM `+reading+` p JOIN huetix_utxo.cursor c USING(network)
 JOIN huetix_m0.projects j ON j.id=p.project_id
 WHERE j.id=$1 AND p.network=$2 AND `+healthy+" AND "+currentPolicy+" FOR SHARE OF c", lookup...).Scan(&height, &script, &addr, &rateText, &low, &high, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return empty, false, orderstore.ErrPaymentNotReady
	}
	if err != nil {
		return empty, false, orderstore.ErrUnavailable
	}
	allowed, err := r.issuanceAllowed(ctx, tx)
	if err != nil {
		return empty, false, orderstore.ErrUnavailable
	}
	if !allowed {
		return empty, false, orderstore.ErrPaymentNotReady
	}
	check, bad := r.script(addr)
	rate, e := decimal.NewFromString(rateText)
	if bad != nil || check != script || e != nil {
		return empty, false, orderstore.ErrUnavailable
	}
	// The project lock also serializes operator policy and callback changes.
	if expected != nil && (expected.Address != addr || expected.CallbackVersion != version) {
		return empty, false, orderstore.ErrIntentConflict
	}
	base, err := baseAmount(price, rate)
	if err != nil || base < low || base > high || low < 294 || (r.method == Bitcoin && high > 2100000000000000) {
		return empty, false, orderstore.ErrInvalid
	}
	// Never reuse an exact amount on a receiver, even after an expired order.
	// Limit the adjustment to 1% and 99 atoms, whichever is less.
	var atoms int64
	err = tx.QueryRowContext(ctx, `SELECT n FROM generate_series($3::bigint,$4::bigint) AS n WHERE NOT EXISTS
 (SELECT FROM huetix_utxo.invoices WHERE network=$1 AND script=$2 AND atoms=n) ORDER BY n LIMIT 1`,
		r.network, script, base, min(high, base+min(99, base/100))).Scan(&atoms)
	if errors.Is(err, sql.ErrNoRows) {
		return empty, false, orderstore.ErrAmountCapacity
	}
	if err != nil {
		return empty, false, orderstore.ErrUnavailable
	}
	trade = rand.Text()[:18]
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_utxo.identities VALUES($1,$2,$3,$4)`, trade, project, ref, r.method); err != nil {
		return empty, false, orderstore.ErrUnavailable
	}
	// Snapshot address, operator consent, rate, depth and the original callback
	// together. A concurrent change must not substitute any of those terms.
	values := []any{trade, project, ref, r.method, price.String(), atoms, base, r.network, script, rateText, height, version}
	result, err := tx.ExecContext(ctx, `WITH stamp AS (SELECT date_trunc('milliseconds',clock_timestamp()) AS created)
 INSERT INTO huetix_utxo.invoices(trade_id,project_id,external_order_id,network,method,address,script,callback_version,price_usd,rate_usd,observed_at,atoms,base_atoms,depth,after_height,created_at,expires_at`+extraColumn+`)
 SELECT $1,j.id,$3,p.network,$4,p.address,p.script,p.callback_version,$5,p.rate_usd,p.observed_at,$6,$7,p.depth,c.height,stamp.created,stamp.created+interval '1 hour'`+extraValue+`
 FROM `+writing+` p JOIN huetix_m0.projects j ON j.id=p.project_id JOIN huetix_utxo.cursor c USING(network) CROSS JOIN stamp
 WHERE j.id=$2 AND p.network=$8 AND p.script=$9 AND p.rate_usd=$10 AND c.height=$11 AND p.callback_version=$12 AND $6::bigint BETWEEN p.minimum AND p.maximum
 AND p.observed_at<=stamp.created AND p.valid_until>stamp.created
 AND `+healthy+" AND "+currentPolicy, append(values, market...)...)
	if err != nil {
		return empty, false, orderstore.ErrUnavailable
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return empty, false, orderstore.ErrPaymentNotReady
	}
	invoice, err := r.scan(tx.QueryRowContext(ctx, invoiceSQL+" WHERE i.trade_id=$1", trade))
	if err != nil || invoice.Project != project || invoice.External != ref || invoice.Trade != trade ||
		invoice.Address != addr || invoice.Script != script || invoice.Atoms != atoms || invoice.USD != price.String() ||
		invoice.CallbackVersion != version || expected != nil && !expected.matches(invoice) {
		return empty, false, orderstore.ErrUnavailable
	}
	if err = authorize(ctx, tx, project); err != nil {
		return empty, false, err
	}
	if r.receipts != nil && r.receipts.Reserve(ctx, invoice) != nil {
		r.hold.Store(true)
		return empty, false, orderstore.ErrPaymentNotReady
	}
	if tx.Commit() != nil {
		if r.receipts != nil {
			r.hold.Store(true)
		}
		return empty, false, orderstore.ErrCommitUnknown
	}
	return invoice, true, nil
}

// A paid invoice is derived from the immutable effect. Public readers never
// synthesize Paid from provisional observations or delivery receipts.
const invoiceSQL = `SELECT i.trade_id,i.project_id,i.external_order_id,i.network,i.method,i.address,i.script,i.callback_version,
 i.price_usd::text,i.rate_usd::text,i.observed_at,i.created_at,i.expires_at,i.atoms,i.base_atoms,i.depth,i.last_eligible_height,coalesce(c.height,0),
 CASE WHEN o.event_id IS NOT NULL THEN 'paid' WHEN c.height>=i.last_eligible_height AND v.valid=0 THEN 'expired' ELSE 'waiting' END,
 coalesce(o.txid,''),
 CASE WHEN o.event_id IS NULL THEN 'not_started' WHEN d.state='delivered' THEN 'acknowledged' WHEN d.state='retry' THEN 'retry' ELSE 'pending' END,
 CASE WHEN c.incident THEN 'reorg'
 WHEN NOT coalesce(` + healthy + `,false) THEN 'source_unavailable' WHEN o.event_id IS NOT NULL THEN '' WHEN v.total>1 THEN 'ambiguous' WHEN v.total=1 AND v.valid=0 THEN 'late'
 WHEN v.total=0 AND x.trade_id IS NOT NULL THEN 'orphaned' ELSE '' END,
 coalesce(c.height-v.first_height+1,0)
 FROM huetix_utxo.invoices i LEFT JOIN huetix_utxo.cursor c USING(network)
 LEFT JOIN huetix_utxo.callback_outbox o ON o.trade_id=i.trade_id
 LEFT JOIN huetix_utxo.callback_delivery d ON d.event_id=o.event_id
 LEFT JOIN huetix_utxo.orphaned x ON x.trade_id=i.trade_id
 CROSS JOIN LATERAL (SELECT count(*) total,min(height) first_height,
 count(*) FILTER (WHERE b.height>i.after_height AND b.height<=i.last_eligible_height) AS valid
 FROM huetix_utxo.observations b WHERE b.trade_id=i.trade_id) v`

type scanner interface{ Scan(...any) error }

func (r *Rail) scan(row scanner) (Invoice, error) {
	var i Invoice
	err := row.Scan(&i.Trade, &i.Project, &i.External, &i.Network, &i.Method, &i.Address, &i.Script, &i.CallbackVersion, &i.USD, &i.Rate, &i.Quoted, &i.Created, &i.Expires, &i.Atoms, &i.Base, &i.Depth, &i.LastHeight, &i.CheckedHeight, &i.State, &i.TxID, &i.Delivery, &i.Issue, &i.Confirmations)
	if errors.Is(err, sql.ErrNoRows) {
		return Invoice{}, orderstore.ErrMissing
	}
	script, bad := r.script(i.Address)
	usd, e := decimal.NewFromString(i.USD)
	rate, e2 := decimal.NewFromString(i.Rate)
	base, e3 := baseAmount(usd, rate)
	if err != nil || bad != nil || script != i.Script || i.Method != r.method || i.Network != r.network || i.CallbackVersion <= 0 || e != nil || e2 != nil || e3 != nil || i.Base != base || i.Atoms < base || i.Atoms-base > min(99, base/100) || i.Confirmations < 0 ||
		(i.State == "paid" && (!hashRE.MatchString(i.TxID) || i.Issue == "" && i.Confirmations < i.Depth)) {
		return Invoice{}, orderstore.ErrUnavailable
	}
	i.USD, i.Rate = usd.String(), rate.String()
	i.Created, i.Expires, i.Quoted = i.Created.UTC(), i.Expires.UTC(), i.Quoted.UTC()
	if r.source == nil && i.Issue == "" {
		i.Issue = "source_unavailable"
	}
	return i, nil
}
func (r *Rail) Get(ctx context.Context, project, key string, byTrade bool) (Invoice, error) {
	if !byTrade && project == "" {
		return Invoice{}, orderstore.ErrInvalid
	}
	col := "i.external_order_id"
	if byTrade {
		col = "i.trade_id"
	}
	return r.scan(r.db.QueryRowContext(ctx, invoiceSQL+" WHERE i.network=$1 AND ($2='' OR i.project_id=$2) AND "+col+"=$3", r.network, project, key))
}
func (r *Rail) List(ctx context.Context, project string, limit int, cursor *orderstore.HistoryCursor) ([]Invoice, bool, error) {
	var after any
	var trade string
	if cursor != nil {
		after = cursor.CreatedAt
		trade = cursor.TradeID
	}
	rows, err := r.db.QueryContext(ctx, invoiceSQL+` WHERE i.network=$1 AND i.project_id=$2 AND ($3::timestamptz IS NULL OR (i.created_at,i.trade_id)<($3,$4)) ORDER BY i.created_at DESC,i.trade_id DESC LIMIT $5`, r.network, project, after, trade, limit+1)
	if err != nil {
		return nil, false, orderstore.ErrUnavailable
	}
	defer rows.Close()
	var out []Invoice
	for rows.Next() {
		i, e := r.scan(rows)
		if e != nil {
			return nil, false, e
		}
		out = append(out, i)
	}
	if rows.Err() != nil {
		return nil, false, orderstore.ErrUnavailable
	}
	return out[:min(len(out), limit)], len(out) > limit, nil
}
