package usdcstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

const (
	AmountPolicy    = "m0-usdc-cent-allocation-v1"
	CallbackProfile = "epusdt-bsc-usdc-v1"
	invoiceTTL      = 20 * time.Minute
	allocationLimit = 5 * time.Second
	maxRaw          = "115792089237316195423570985008687907853269984665640564039457584007913129639935"
)

type Quote struct {
	RateUSDPerUSDC, SourceVersion string
	ObservedAt                    time.Time
}

type Invoice struct {
	TradeID, ProjectID, ExternalID, Method, Contract, Recipient           string
	PriceUSD, RateUSDPerUSDC, BaseAmount, Adjustment, Amount, RawAmount   string
	QuoteSourceVersion, AmountPolicy, CallbackProfile, PaymentURL, Status string
	ChainID, StartHeight, CallbackVersion                                 int64
	Decimals                                                              int
	QuoteObservedAt, CreatedAt, ExpiresAt                                 time.Time
}

type IssueTarget struct {
	ProjectID, Recipient string
	CallbackVersion      int64
}

// IssueBoundary is read under the allocation's existing project/recipient and
// watch locks, not supplied by HTTP. The callback belongs to the same frozen
// version that will be stored on the invoice.
type IssueBoundary struct {
	IssueTarget
	Height, BlockTime uint64
	BlockHash         string
	Destination, Key  string
}

// IssueLease is acquired before the external quote. Its final check must do
// no RPC or SQL: either deny with nil, or hold the current in-process proof
// until the caller releases it immediately after the bounded Commit.
type IssueLease func(IssueBoundary) (release func())

type Issuer struct {
	CheckIssue     orderstore.IssueCheck
	DB             *sql.DB
	Quote          func(context.Context) (Quote, error)
	OpenReadiness  func(context.Context, IssueTarget) (IssueLease, error)
	CheckoutOrigin string
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type Authorize func(context.Context, *sql.Tx, string) error

func (i Issuer) CreateAuthorized(ctx context.Context, project string, intent orderstore.Intent, auth Authorize) (Invoice, bool, error) {
	amount, ok := positiveDecimal(intent.PriceUSD, 32, 2)
	if i.DB == nil || auth == nil || project == "" || !externalID(intent.ExternalOrderID) || !ok {
		return Invoice{}, false, orderstore.ErrInvalid
	}
	priceCents := new(big.Int).Quo(new(big.Int).Mul(amount.Num(), big.NewInt(100)), amount.Denom())
	price := cents(priceCents)
	ref := intent.ExternalOrderID
	// Always check the immutable shared intent before consulting a provider or
	// current settings. No new read namespace and no provider call on replay.
	prior, err := i.preflight(ctx, project, ref, price, auth)
	if !errors.Is(err, orderstore.ErrMissing) {
		return prior, false, err
	}
	origin := buyerOrigin(i.CheckoutOrigin)
	if i.OpenReadiness == nil || i.Quote == nil || origin == "" {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	var address sql.NullString
	var callback sql.NullInt64
	err = i.DB.QueryRowContext(ctx, `SELECT current_address,callback_version FROM huetix_m0.projects WHERE id=$1`, project).Scan(&address, &callback)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (!address.Valid || !callback.Valid || callback.Int64 <= 0 ||
		!nonzero(address.String, 20) || address.String == Contract || address.String == orderstore.TokenContract)) {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	if err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	target := IssueTarget{ProjectID: project, Recipient: address.String, CallbackVersion: callback.Int64}
	lease, err := i.OpenReadiness(ctx, target)
	if err != nil || lease == nil {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	quote, err := i.Quote(ctx)
	if err != nil || quote.ObservedAt.IsZero() || quote.SourceVersion == "" || len(quote.SourceVersion) > 128 ||
		strings.TrimSpace(quote.SourceVersion) != quote.SourceVersion || !utf8.ValidString(quote.SourceVersion) ||
		strings.IndexFunc(quote.SourceVersion, unicode.IsControl) >= 0 {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	base, ok := baseCents(priceCents, quote.RateUSDPerUSDC)
	if !ok {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	return i.allocate(ctx, target, ref, price, origin, base, quote, auth, lease)
}

func (i Issuer) preflight(ctx context.Context, project, ref, price string, auth Authorize) (Invoice, error) {
	tx, err := i.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Invoice{}, orderstore.ErrUnavailable
	}
	defer tx.Rollback()
	// Use the same project → authorization order as final allocation. Read
	// the identity in a new READ COMMITTED statement after any lock wait.
	var locked string
	err = tx.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 FOR UPDATE`, project).Scan(&locked)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Invoice{}, orderstore.ErrUnavailable
	}
	if err = auth(ctx, tx, project); err != nil {
		return Invoice{}, err
	}
	return priorIntent(ctx, tx, project, ref, price)
}

func priorIntent(ctx context.Context, q queryer, project, ref, price string) (Invoice, error) {
	var trade, method, policy string
	var priceMatches sql.NullBool
	err := q.QueryRowContext(ctx, `SELECT trade_id,method,amount_policy,price_usd=$3::numeric FROM huetix_m0.orders
	  WHERE (project_id,external_order_id)=($1,$2)`, project, ref, price).Scan(&trade, &method, &policy, &priceMatches)
	if errors.Is(err, sql.ErrNoRows) {
		return Invoice{}, orderstore.ErrMissing
	}
	if err != nil {
		return Invoice{}, orderstore.ErrUnavailable
	}
	if !priceMatches.Valid {
		if method != "usdt.bep20" || policy != "bsc-usdt-fiat-cent-half-up-v1" || !usdcCanonicalTradeID(trade) {
			return Invoice{}, orderstore.ErrUnavailable
		}
		return Invoice{}, usdcFixedFiatPrior(ctx, q, project, ref, trade)
	}
	if policy == "bsc-usdt-fiat-cent-half-up-v1" {
		return Invoice{}, orderstore.ErrUnavailable
	}
	if method != Method {
		return Invoice{}, orderstore.ErrIntentConflict
	}
	if policy != AmountPolicy || !usdcCanonicalTradeID(trade) {
		return Invoice{}, orderstore.ErrUnavailable
	}
	if !priceMatches.Bool {
		return Invoice{}, orderstore.ErrIntentConflict
	}
	var o Invoice
	err = q.QueryRowContext(ctx, `SELECT trade_id,project_id,external_order_id,method,chain_id,token_contract,recipient,
	  price_usd::text,usdc_rate_usd_per_asset::text,usdc_base_amount::text,usdc_adjustment_amount::text,usdc_payable_amount::text,
	  trunc(payable_raw)::text,quote_source_version,amount_policy,usdc_callback_profile,payment_url,start_height,callback_version,
	  quote_observed_at,created_at,expires_at,CASE WHEN status='waiting' AND expires_at<=clock_timestamp() THEN 'expired' ELSE status END
	  FROM huetix_m0.orders WHERE (project_id,external_order_id,method,trade_id)=($1,$2,$3,$4)`, project, ref, Method, trade).Scan(
		&o.TradeID, &o.ProjectID, &o.ExternalID, &o.Method, &o.ChainID, &o.Contract, &o.Recipient, &o.PriceUSD, &o.RateUSDPerUSDC,
		&o.BaseAmount, &o.Adjustment, &o.Amount, &o.RawAmount, &o.QuoteSourceVersion, &o.AmountPolicy, &o.CallbackProfile,
		&o.PaymentURL, &o.StartHeight, &o.CallbackVersion, &o.QuoteObservedAt, &o.CreatedAt, &o.ExpiresAt, &o.Status)
	if err != nil || o.AmountPolicy != policy || o.ChainID != 56 || o.Contract != Contract {
		return Invoice{}, orderstore.ErrUnavailable
	}
	o.Decimals = Decimals
	o.QuoteObservedAt, o.CreatedAt, o.ExpiresAt = o.QuoteObservedAt.UTC(), o.CreatedAt.UTC(), o.ExpiresAt.UTC()
	return o, nil
}

// Inspect only bounded saved terms on the same already authorized typed
// identity. Old schemas never need the optional table or columns on the
// ordinary USD path. Neither validation nor the result is payment evidence.
func usdcFixedFiatPrior(ctx context.Context, q queryer, project, ref, trade string) error {
	row := fiatorder.CheckoutRowV2{TradeID: trade, Method: "usdt.bep20"}
	var raw sql.NullString
	err := q.QueryRowContext(ctx, `SELECT
	  CASE WHEN pg_catalog.octet_length(o.fixed_fiat_terms_v1::text)<=$5 THEN o.fixed_fiat_terms_v1::text END,
	  o.recipient,pg_catalog.trunc(o.payable_raw)::text,o.created_at,o.expires_at,o.status
	FROM huetix_m0.orders o
	WHERE (o.project_id,o.external_order_id,o.trade_id)=($1,$2,$3)
	  AND (o.method,o.chain_id,o.token_contract)=('usdt.bep20',56,$4)
	  AND o.amount_policy='bsc-usdt-fiat-cent-half-up-v1'
	  AND o.price_usd IS NULL AND o.rate_usd_per_usdt IS NULL
	  AND EXISTS(SELECT FROM huetix_m0.fixed_fiat_callback_versions v
	    WHERE (v.project_id,v.version)=(o.project_id,o.fixed_fiat_callback_version)
	      AND v.version=o.callback_version AND v.profile='huetix-paid-v2')`,
		project, ref, trade, orderstore.TokenContract, fiatorder.SavedTermsV1MaxBytes).
		Scan(&raw, &row.Recipient, &row.PayableRaw, &row.CreatedAt, &row.ExpiresAt, &row.Status)
	if err != nil || !raw.Valid {
		return orderstore.ErrUnavailable
	}
	terms, err := fiatorder.ReadSavedJSONV1(raw.String)
	if err != nil || terms.DTO().Evidence.Mode != fiatorder.Manual {
		return orderstore.ErrUnavailable
	}
	if _, err := fiatorder.ProjectCheckoutV2(row, terms); err != nil {
		return orderstore.ErrUnavailable
	}
	return orderstore.ErrIntentConflict
}

func usdcCanonicalTradeID(id string) bool {
	if len(id) != 18 {
		return false
	}
	for j := 0; j < len(id); j++ {
		c := id[j]
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
			return false
		}
	}
	return true
}

const selectCents = `
SELECT candidate.k
FROM generate_series(0,100) AS candidate(k)
CROSS JOIN LATERAL(SELECT ($4::numeric+candidate.k)*10000000000000000 AS raw) AS offer
WHERE offer.raw<=$5::numeric
  AND NOT EXISTS (SELECT FROM huetix_m0.amount_reservations r WHERE
      (r.chain_id,r.token_contract,r.recipient,r.payable_raw)=(56,$1,$2,offer.raw))
  AND NOT EXISTS (SELECT FROM huetix_m0.orders o WHERE
      (o.chain_id,o.token_contract,o.recipient,o.payable_raw)=(56,$1,$2,offer.raw) AND o.expires_at>$3)
ORDER BY candidate.k LIMIT 1`

func (i Issuer) allocate(ctx context.Context, target IssueTarget, ref, price, origin string, base *big.Int, quote Quote, auth Authorize, lease IssueLease) (Invoice, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, allocationLimit)
	defer cancel()
	project := target.ProjectID
	cxn, err := i.DB.Conn(ctx)
	if err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	defer cxn.Close()
	tx, err := cxn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	defer tx.Rollback()

	// Same lock order and unique identity as the existing BSC and TON writers.
	var recipient sql.NullString
	var cb sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT current_address,callback_version FROM huetix_m0.projects WHERE id=$1 FOR UPDATE`, project).Scan(&recipient, &cb)
	if errors.Is(err, sql.ErrNoRows) {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	if err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	if err = auth(ctx, tx, project); err != nil {
		return Invoice{}, false, err
	}
	if p, err := priorIntent(ctx, tx, project, ref, price); !errors.Is(err, orderstore.ErrMissing) {
		return p, false, err
	}
	if i.CheckIssue != nil {
		if err := i.CheckIssue(ctx, tx, project); err != nil {
			return Invoice{}, false, err
		}
	}
	if !recipient.Valid || recipient.String != target.Recipient || !cb.Valid || cb.Int64 != target.CallbackVersion {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	var owned string
	err = tx.QueryRowContext(ctx, `SELECT address FROM huetix_m0.recipients WHERE (project_id,address)=($1,$2) FOR UPDATE`,
		project, recipient.String).Scan(&owned)
	if errors.Is(err, sql.ErrNoRows) {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	if err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	// The locked project pins the callback pointer. Version rows are
	// immutable (the runtime only has SELECT/INSERT); only the watch
	// requires an additional shared row lock.
	var start int64
	boundary := IssueBoundary{IssueTarget: target}
	err = tx.QueryRowContext(ctx, `SELECT w.start_height,w.height,w.block_hash,w.block_time,c.destination,c.signing_key
	  FROM huetix_m0.usdc_scan_cursors w
	  JOIN huetix_m0.callback_versions c ON c.project_id=w.project_id AND c.version=$3
	  WHERE (w.project_id,w.recipient)=($1,$2) AND w.checked AND NOT w.incident AND c.bsc_usdc_profile=$4 FOR SHARE OF w`,
		project, owned, cb.Int64, CallbackProfile).Scan(&start, &boundary.Height, &boundary.BlockHash, &boundary.BlockTime, &boundary.Destination, &boundary.Key)
	if errors.Is(err, sql.ErrNoRows) {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	if err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	if age := now.Sub(quote.ObservedAt); age > 5*time.Minute || age < -time.Minute {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	at := now.UTC().Truncate(time.Second)
	expiry := at.Add(invoiceTTL)
	if _, err := tx.ExecContext(ctx, `DELETE FROM huetix_m0.amount_reservations
	  WHERE chain_id=56 AND token_contract=$1 AND recipient=$2 AND expires_at<=$3`, Contract, owned, at); err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	var adj int64
	err = tx.QueryRowContext(ctx, selectCents, Contract, owned, at, base.String(), maxRaw).Scan(&adj)
	if errors.Is(err, sql.ErrNoRows) {
		return Invoice{}, false, orderstore.ErrAmountCapacity
	}
	if err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	final := new(big.Int).Add(base, big.NewInt(adj))
	raw := new(big.Int).Mul(final, centRaw()).String()
	trade := rand.Text()[:18]
	payURL := origin + "/pay/checkout/" + trade
	_, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.orders
	  (trade_id,project_id,external_order_id,method,chain_id,token_contract,recipient,price_usd,payable_raw,
	   usdc_rate_usd_per_asset,usdc_base_amount,usdc_adjustment_amount,usdc_payable_amount,amount_policy,
	   quote_source_version,quote_observed_at,payment_url,start_height,callback_version,created_at,expires_at,
	   status,usdc_watch_recipient,usdc_callback_profile)
	  VALUES($1,$2,$3,$4,56,$5,$6,$7::numeric,$8::numeric,$9::numeric,$10::numeric,$11::numeric,$12::numeric,
	    $13,$14,$15,$16,$17,$18,$19,$20,'waiting',$6,$21)`,
		trade, project, ref, Method, Contract, owned, price, raw, quote.RateUSDPerUSDC, cents(base), cents(big.NewInt(adj)), cents(final),
		AmountPolicy, quote.SourceVersion, quote.ObservedAt.UTC().Truncate(time.Microsecond), payURL, start, cb.Int64, at, expiry, CallbackProfile)
	if err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.amount_reservations
	  (chain_id,token_contract,recipient,payable_raw,trade_id,expires_at) VALUES(56,$1,$2,$3::numeric,$4,$5)`,
		Contract, owned, raw, trade, expiry)
	if err != nil {
		return Invoice{}, false, orderstore.ErrUnavailable
	}
	got, err := priorIntent(ctx, tx, project, ref, price)
	if err != nil {
		return Invoice{}, false, err
	}
	// Acquire only after the SQL locks/writes, just before committing.
	// Outage publication cannot interleave with this final readiness decision.
	release := lease(boundary)
	if release == nil {
		return Invoice{}, false, orderstore.ErrPaymentNotReady
	}
	if err = func() error {
		defer release()
		return tx.Commit()
	}(); err != nil {
		_ = cxn.Raw(func(any) error { return driver.ErrBadConn })
		return Invoice{}, false, fmt.Errorf("%w: %w", orderstore.ErrCommitUnknown, err)
	}
	return got, true, nil
}

func centRaw() *big.Int { return big.NewInt(10_000_000_000_000_000) }

func cents(n *big.Int) string {
	s := n.String()
	if len(s) < 3 {
		s = strings.Repeat("0", 3-len(s)) + s
	}
	return s[:len(s)-2] + "." + s[len(s)-2:]
}

func baseCents(price *big.Int, rate string) (*big.Int, bool) {
	r, ok := positiveDecimal(rate, 64, 0)
	if !ok {
		return nil, false
	}
	num := new(big.Int).Mul(price, r.Denom())
	q, rem := new(big.Int), new(big.Int)
	q.QuoRem(num, r.Num(), rem)
	if rem.Lsh(rem, 1).Cmp(r.Num()) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	if q.Sign() == 0 {
		q.SetInt64(1)
	}
	if new(big.Int).Mul(q, centRaw()).BitLen() > 256 {
		return nil, false
	}
	return q, true
}

func positiveDecimal(s string, maxLen, maxScale int) (*big.Rat, bool) {
	if s == "" || len(s) > maxLen {
		return nil, false
	}
	whole, frac, dot := strings.Cut(s, ".")
	if whole == "" || (len(whole) > 1 && whole[0] == '0') ||
		(dot && (frac == "" || (maxScale > 0 && len(frac) > maxScale))) {
		return nil, false
	}
	for _, part := range []string{whole, frac} {
		for _, n := range part {
			if n < '0' || n > '9' {
				return nil, false
			}
		}
	}
	value, ok := new(big.Rat).SetString(s)
	return value, ok && value.Sign() > 0
}

func externalID(s string) bool {
	return len(s) > 0 && len(s) <= 128 && utf8.ValidString(s) && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0
}

func buyerOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" ||
		u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || (u.Path != "" && u.Path != "/") {
		return ""
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return ""
		}
	}
	return "https://" + u.Host
}
