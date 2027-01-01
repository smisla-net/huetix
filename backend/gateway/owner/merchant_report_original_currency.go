package owner

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/shopspring/decimal"
)

const originalReportV2View = "original_currency_v2"
const originalReportV2Disposition = "attachment; filename=\"huetix-project-original-currency-v2.csv\""
const originalReportV2Coverage = "ledger20_saved_usd_and_typed_rub"

// The count covers both kinds of entry, not merely distinct trades. An
// invoice issued and booked during the same period contributes two entries.
const originalReportV2MaxEntries = 2048

var errOriginalReportV2Limit = errors.New("original currency report window exceeds bounded entries")

type originalReportV2Currency struct {
	Currency            string                 `json:"currency"`
	Scale               uint8                  `json:"scale"`
	InvoicedOriginal    originalReportAmount   `json:"invoiced_original"`
	BookedOriginal      originalReportAmount   `json:"booked_original"`
	IssuedOrderStatuses originalReportStatuses `json:"issued_order_statuses"`
}

type originalMerchantReportV2 struct {
	View             string                      `json:"view"`
	From             string                      `json:"from"`
	To               string                      `json:"to"`
	AsOf             string                      `json:"as_of"`
	Coverage         string                      `json:"coverage"`
	InvoiceTimeBasis string                      `json:"invoice_time_basis"`
	BookingTimeBasis string                      `json:"booking_time_basis"`
	StatusTimeBasis  string                      `json:"status_time_basis"`
	CurrencyTotals   [2]originalReportV2Currency `json:"currency_totals"`
}

func originalReportV2Range(raw string) (time.Time, time.Time, bool) {
	if len(raw) > 240 {
		return time.Time{}, time.Time{}, false
	}
	q, err := url.ParseQuery(raw)
	if err != nil || len(q) != 3 || len(q["view"]) != 1 || q.Get("view") != originalReportV2View {
		return time.Time{}, time.Time{}, false
	}
	q.Del("view")
	return reportRange(q.Encode())
}

// The launcher still owns full ledger validation. This opt-in route refuses
// stock, hard-OFF, lab, partial and future profiles before parsing any order.
const originalReportV2Profile = `
WITH allowed(version, name) AS (VALUES
 (1,'projects'),(2,'orders'),(3,'scanner'),(4,'settlement'),(5,'delivery'),
 (6,'ton-native'),(7,'ton-usdt'),(8,'bsc-usdc'),(9,'bsc-usdc-issuance'),
 (10,'bsc-native-bnb-observation'),(11,'bsc-native-bnb-settlement'),(12,'bsc-native-bnb-issuance'),
 (13,'tron-pilot'),(14,'ethereum-token-pilot'),(15,'ethereum-token-usdc'),
 (16,'ethereum-native-plain'),(17,'ethereum-native-delegated'),(18,'bsc-usdc-preview-debt'),
 (19,'fixed-fiat-hard-off-v1'),(20,'fixed-fiat-read-drain-v1')
), installed AS (
 SELECT count(*)=20 AND min(m.version)=1 AND max(m.version)=20
  AND bool_and(a.name IS NOT NULL AND m.runtime_role=current_user)
  AND count(*) FILTER (WHERE m.version=19 AND m.checksum='0360ecd00f9e7b419b60872b758d38842e9479d674d7b12df69654cab267fae1')=1
  AND count(*) FILTER (WHERE m.version=20 AND m.checksum='1559663262dc44b742e1edf9251ed7494213b40f97f01c45d3faae39a3715315')=1 AS exact
 FROM huetix_m0.schema_migrations m LEFT JOIN allowed a ON (a.version,a.name)=(m.version,m.name)
), relations AS (
 SELECT 'huetix_m0.orders'::pg_catalog.regclass AS orders, pg_catalog.to_regclass('huetix_m0.fixed_fiat_callback_versions') AS binding
), typed_cols AS (
 SELECT a.attname,a.attnum,a.atttypid,a.attnotnull
 FROM relations r JOIN pg_catalog.pg_attribute a ON a.attrelid=r.orders
 WHERE a.attnum>0 AND NOT a.attisdropped
   AND a.attname IN ('project_id','price_usd','fixed_fiat_terms_v1','fixed_fiat_callback_version')
)
SELECT (
 i.exact AND session_user=current_user
 AND pg_catalog.to_regclass('huetix_m0.eth_delegated_positive') IS NOT NULL
 AND pg_catalog.to_regclass('huetix_m0.eth_delegated_fact') IS NOT NULL
 AND pg_catalog.to_regclass('huetix_m0.eth_delegated_disposition') IS NOT NULL
 AND pg_catalog.to_regclass('huetix_m0.usdc_preview_debt') IS NOT NULL
 AND (SELECT count(*)=4 AND bool_and(CASE a.attname
        WHEN 'fixed_fiat_terms_v1' THEN a.atttypid='pg_catalog.jsonb'::pg_catalog.regtype AND NOT a.attnotnull
           AND NOT pg_catalog.has_column_privilege(r.orders,a.attnum,'INSERT,UPDATE,REFERENCES')
        WHEN 'fixed_fiat_callback_version' THEN a.atttypid='pg_catalog.int8'::pg_catalog.regtype AND NOT a.attnotnull
           AND NOT pg_catalog.has_column_privilege(r.orders,a.attnum,'INSERT,UPDATE,REFERENCES')
        WHEN 'price_usd' THEN a.atttypid='pg_catalog.numeric'::pg_catalog.regtype AND NOT a.attnotnull
        WHEN 'project_id' THEN a.atttypid='pg_catalog.text'::pg_catalog.regtype AND a.attnotnull
        ELSE false END) FROM typed_cols a)
 AND EXISTS (SELECT FROM pg_catalog.pg_class b WHERE b.oid=r.binding AND b.relkind='r'
     AND b.relpersistence='p' AND NOT b.relispartition AND NOT b.relrowsecurity AND NOT b.relforcerowsecurity
     AND pg_catalog.has_table_privilege(b.oid,'SELECT')
     AND NOT pg_catalog.has_any_column_privilege(b.oid,'INSERT,UPDATE,REFERENCES')
     AND NOT pg_catalog.has_table_privilege(b.oid,'DELETE,TRUNCATE,TRIGGER,MAINTAIN'))
 AND (SELECT count(*)=3 AND bool_and(c.convalidated AND c.conenforced AND c.conislocal
        AND c.conparentid=0 AND c.coninhcount=0 AND CASE c.conname
          WHEN 'm0_fixed_fiat_read_drain_order_callback' THEN c.contype='f'
           AND c.confrelid=r.binding AND c.confkey=ARRAY[1,2]::pg_catalog.int2[]
           AND c.conkey=ARRAY[(SELECT a.attnum FROM typed_cols a WHERE a.attname='project_id'),
                             (SELECT a.attnum FROM typed_cols a WHERE a.attname='fixed_fiat_callback_version')]
          ELSE c.contype='c' END)
        FROM pg_catalog.pg_constraint c WHERE c.conrelid=r.orders AND c.conname IN (
            'm0_order_rail_shape_eth_fixed_fiat_read_drain','m0_fixed_fiat_read_drain_order_shape','m0_fixed_fiat_read_drain_order_callback'))
 AND NOT EXISTS (SELECT FROM pg_catalog.pg_constraint c WHERE c.conrelid=r.orders AND c.conname IN (
       'm0_order_rail_shape_eth','m0_fixed_fiat_orders_off_v1','m0_fixed_fiat_lab_issue_shape','m0_fixed_fiat_lab_off_v1'))
) IS TRUE FROM installed i CROSS JOIN relations r
`

const originalReportV2Rows = `
), report_guard AS (
 SELECT transaction_timestamp() AS at, (`
const originalReportV2Relevant = `
) AS broken FROM project_scope
), saved_effects AS (
 SELECT DISTINCT trade_id FROM facts
), scopes AS MATERIALIZED (
 SELECT o.trade_id, true AS issued, e.trade_id IS NOT NULL AS has_effect
 FROM project_scope p JOIN huetix_m0.orders o ON o.project_id=p.id
 LEFT JOIN saved_effects e ON e.trade_id=o.trade_id
 WHERE o.created_at >= $3::timestamptz AND o.created_at < $4::timestamptz
 UNION ALL
 SELECT f.trade_id, false, true
 FROM facts f
 WHERE f.included_epoch >= extract(epoch FROM $3::timestamptz)
   AND f.included_epoch < extract(epoch FROM $4::timestamptz)
 LIMIT $5
), entries AS (
 SELECT s.issued, s.has_effect, o.status, o.created_at, o.expires_at,
   CASE WHEN o.fixed_fiat_terms_v1 IS NULL AND o.fixed_fiat_callback_version IS NULL
      AND k.method IS NOT NULL AND o.price_usd>=0.01 AND o.price_usd<1e29::numeric
      AND o.price_usd=pg_catalog.trunc(o.price_usd,2)
     THEN pg_catalog.trunc(o.price_usd*100)::text END AS usd_minor,
   (o.method='usdt.bep20' AND o.chain_id=56
      AND o.token_contract='0x55d398326f99059ff775485246999027b3197955'
      AND o.amount_policy='bsc-usdt-fiat-cent-half-up-v1' AND o.start_height>0
      AND o.price_usd IS NULL AND o.rate_usd_per_usdt IS NULL
      AND o.fixed_fiat_callback_version=o.callback_version AND o.fixed_fiat_callback_version>0
      AND v.profile='huetix-paid-v2'
      AND o.payable_raw=pg_catalog.trunc(o.payable_raw)
      AND o.payable_raw BETWEEN 1 AND 115792089237316195423570985008687907853269984665640564039457584007913129639935
      AND o.payable_usdt*1000000000000000000=o.payable_raw) IS TRUE AS typed,
   CASE WHEN o.fixed_fiat_terms_v1 IS NOT NULL THEN o.trade_id END AS trade_id,
   CASE WHEN o.fixed_fiat_terms_v1 IS NOT NULL THEN o.recipient END AS recipient,
   CASE WHEN o.fixed_fiat_terms_v1 IS NOT NULL AND o.payable_raw BETWEEN 1 AND 115792089237316195423570985008687907853269984665640564039457584007913129639935
      AND o.payable_raw=pg_catalog.trunc(o.payable_raw) THEN pg_catalog.trunc(o.payable_raw)::text END AS raw,
   CASE WHEN pg_catalog.octet_length(o.fixed_fiat_terms_v1::text)<=8192 THEN o.fixed_fiat_terms_v1::text END AS terms,
   CASE WHEN o.fixed_fiat_terms_v1 IS NOT NULL AND pg_catalog.octet_length(o.base_usdt::text)<=80 THEN o.base_usdt::text END AS base_amount,
   CASE WHEN o.fixed_fiat_terms_v1 IS NOT NULL AND pg_catalog.octet_length(o.adjustment_usdt::text)<=80 THEN o.adjustment_usdt::text END AS adjustment,
   CASE WHEN o.fixed_fiat_terms_v1 IS NOT NULL AND pg_catalog.octet_length(o.quote_source_version)<=96 THEN o.quote_source_version END AS revision,
   CASE WHEN o.fixed_fiat_terms_v1 IS NOT NULL THEN o.quote_observed_at END AS observed
 FROM scopes s JOIN huetix_m0.orders o ON o.trade_id=s.trade_id
 JOIN project_scope p ON p.id=o.project_id
 LEFT JOIN known_usd k ON (k.method,k.policy)=(o.method,o.amount_policy)
 LEFT JOIN huetix_m0.fixed_fiat_callback_versions v ON (v.project_id,v.version)=(o.project_id,o.fixed_fiat_callback_version)
)
SELECT g.at,g.broken,e.issued,e.has_effect,e.status,e.created_at,e.expires_at,e.usd_minor,e.typed,
       e.trade_id,e.recipient,e.raw,e.terms,e.base_amount,e.adjustment,e.revision,e.observed
FROM report_guard g LEFT JOIN entries e ON NOT g.broken;
`

// Typed RUB uses the ordinary BSC lower height bound and the same
// whole-second [created,expires) inclusion window as its locked settler.
// The canonical lateral join yields no fact for an invalid matching receipt;
// the existing whole-history null-evidence check then refuses the report.
const originalReportV2BSCBooking = `
        WHERE o.method='usdt.bep20' AND (b.chain_id,b.tx_hash,b.ordinal)=(e.chain_id,e.tx_hash,e.ordinal)
            AND (b.contract,b.recipient)=(o.token_contract,o.recipient) AND b.state='settled'`
const originalReportV2TypedWindow = `
            AND ((o.fixed_fiat_terms_v1 IS NULL AND o.fixed_fiat_callback_version IS NULL
                       AND o.amount_policy<>'bsc-usdt-fiat-cent-half-up-v1')
                 OR (o.start_height>0 AND b.block_height>=o.start_height
                       AND b.block_time>0 AND b.block_time<253402300799
                       AND o.created_at=pg_catalog.date_trunc('second',o.created_at)
                       AND o.expires_at=o.created_at+interval '1200 seconds'
                       AND b.block_time::numeric>=extract(epoch FROM o.created_at)
                       AND b.block_time::numeric<extract(epoch FROM o.expires_at)))`

// Use the same canonical linkage/whole-history checks and USD method/policy
// table as the two physically tested views. Never copy an alternate receipt
// predicate or let a request supply any SQL. Anchor drift fails closed.
func originalReportV2SQL() (string, bool) {
	const totals = "\n), totals AS (\n"
	const trade = "\n    SELECT o.method, o.status,"
	const guard = "\n    EXISTS(SELECT 1 FROM identity_conflict)"
	const end = "\nFROM project_scope p LEFT JOIN totals ON true ORDER BY totals.method;\n"
	const delegated = "-- OPTIONAL_DELEGATED_EVIDENCE"
	const usd = "\n), known_usd(method, policy) AS (VALUES\n"
	if strings.Count(merchantReportSQL, totals) != 1 || strings.Count(merchantReportSQL, trade) != 1 ||
		strings.Count(merchantReportSQL, guard) != 1 || strings.Count(merchantReportSQL, originalReportV2BSCBooking) != 1 ||
		!strings.HasSuffix(merchantReportSQL, end) ||
		!strings.HasPrefix(originalReportAggregation, usd) {
		return "", false
	}
	prefix, tail, _ := strings.Cut(merchantReportSQL, totals)
	_, expr, ok := strings.Cut(tail, guard)
	knownUSD, _, known := strings.Cut(originalReportAggregation, "), saved_effects AS (")
	if !ok || !known || !strings.HasSuffix(expr, end) || strings.Count(prefix, delegated) != 1 || !strings.Contains(prefix, trade) || !strings.Contains(prefix, originalReportV2BSCBooking) {
		return "", false
	}
	prefix = strings.Replace(prefix, trade, "\n    SELECT o.trade_id, o.method, o.status,", 1)
	prefix = strings.Replace(prefix, delegated, merchantReportDelegated, 1)
	prefix = strings.Replace(prefix, originalReportV2BSCBooking, originalReportV2BSCBooking+originalReportV2TypedWindow, 1)
	return prefix + knownUSD + originalReportV2Rows + strings.TrimSpace(guard) + strings.TrimSuffix(expr, end) + originalReportV2Relevant, true
}

type originalReportV2Entry struct {
	issued, effect, typed                                                 sql.NullBool
	status, usd, trade, recipient, raw, terms, base, adjustment, revision sql.NullString
	created, expires, observed                                            sql.NullTime
}

func (e originalReportV2Entry) money() (int, string, bool) {
	if e.usd.Valid && !e.typed.Bool && !e.terms.Valid {
		return 0, e.usd.String, true
	}
	if e.usd.Valid || !e.typed.Valid || !e.typed.Bool || !e.terms.Valid || !e.trade.Valid || !e.recipient.Valid ||
		!e.raw.Valid || !e.revision.Valid || !e.observed.Valid || !e.base.Valid || !e.adjustment.Valid {
		return 0, "", false
	}
	terms, err := fiatorder.ReadSavedJSONV1(e.terms.String)
	if err != nil {
		return 0, "", false
	}
	saved := terms.DTO()
	exact := func(raw, validated string) bool {
		a, errA := decimal.NewFromString(raw)
		b, errB := decimal.NewFromString(validated)
		return errA == nil && errB == nil && a.Equal(b)
	}
	if saved.Original.Currency != fiatamount.RUB || saved.Allocation.Step > 4 ||
		saved.Evidence.Mode != fiatorder.Manual || saved.Evidence.SourceRevision != e.revision.String ||
		!saved.Evidence.EffectiveAt.Equal(e.observed.Time) || !exact(e.base.String, saved.Allocation.BaseAsset) ||
		!exact(e.adjustment.String, saved.Allocation.Adjustment) {
		return 0, "", false
	}
	view, err := fiatorder.ProjectCheckoutV2(fiatorder.CheckoutRowV2{
		TradeID: e.trade.String, Method: fiatamount.BSCUSDTMethod, Recipient: e.recipient.String,
		PayableRaw: e.raw.String, Status: e.status.String, CreatedAt: e.created.Time, ExpiresAt: e.expires.Time,
	}, terms)
	if err != nil || view.Fiat != fiatamount.RUB {
		return 0, "", false
	}
	return 1, view.Minor, true
}

func (s *Service) readOriginalMerchantReportV2(ctx context.Context, project string, from, to time.Time) (originalMerchantReportV2, error) {
	var out originalMerchantReportV2
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SET LOCAL jit=off"); err != nil {
		return out, err
	}
	var admitted bool
	if err = tx.QueryRowContext(ctx, originalReportV2Profile).Scan(&admitted); err != nil || !admitted {
		return out, errReportEvidence
	}
	query, ok := originalReportV2SQL()
	if !ok {
		return out, errReportEvidence
	}
	rows, err := tx.QueryContext(ctx, query, project, s.config.Username, from, to, originalReportV2MaxEntries+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()

	var sums [2][2]big.Int
	for n, code := range [...]fiatamount.Currency{fiatamount.USD, fiatamount.RUB} {
		d, ok := fiatamount.LookupDenomination(code)
		if !ok || d.MinorUnits != 2 {
			return out, errReportEvidence
		}
		out.CurrencyTotals[n].Currency, out.CurrencyTotals[n].Scale = string(d.Currency), d.MinorUnits
	}
	var asOf time.Time
	count := 0
	sentinel := false
	for rows.Next() {
		var e originalReportV2Entry
		var at time.Time
		var broken bool
		if err = rows.Scan(&at, &broken, &e.issued, &e.effect, &e.status, &e.created, &e.expires, &e.usd, &e.typed,
			&e.trade, &e.recipient, &e.raw, &e.terms, &e.base, &e.adjustment, &e.revision, &e.observed); err != nil {
			return out, err
		}
		if broken || at.IsZero() || (!asOf.IsZero() && !asOf.Equal(at)) || sentinel {
			return out, errReportEvidence
		}
		asOf = at.UTC()
		if !e.issued.Valid {
			if count != 0 || e.effect.Valid || e.status.Valid || e.trade.Valid || e.usd.Valid || e.typed.Valid || e.terms.Valid {
				return out, errReportEvidence
			}
			sentinel = true
			continue
		}
		count++
		if count > originalReportV2MaxEntries {
			return out, errOriginalReportV2Limit
		}
		if !e.effect.Valid || !e.status.Valid || !e.created.Valid || !e.expires.Valid ||
			e.created.Time.IsZero() || !e.expires.Time.After(e.created.Time) || e.effect.Bool && e.status.String != "paid" {
			return out, errReportEvidence
		}
		idx, minor, ok := e.money()
		if !ok || len(minor) > 31 {
			return out, errReportEvidence
		}
		if _, ok = originalReportDecimal(minor); !ok || minor == "0" {
			return out, errReportEvidence
		}
		value, ok := new(big.Int).SetString(minor, 10)
		if !ok {
			return out, errReportEvidence
		}
		t := &out.CurrencyTotals[idx]
		if !e.issued.Bool {
			if !e.effect.Bool {
				return out, errReportEvidence
			}
			sums[idx][1].Add(&sums[idx][1], value)
			t.BookedOriginal.Count++
			continue
		}
		sums[idx][0].Add(&sums[idx][0], value)
		t.InvoicedOriginal.Count++
		st := &t.IssuedOrderStatuses
		switch e.status.String {
		case "waiting":
			if e.expires.Time.After(asOf) {
				st.Waiting++
			} else {
				st.Expired++
			}
		case "expired":
			st.Expired++
		case "cancelled":
			st.Cancelled++
		case "paid":
			if e.effect.Bool {
				st.BookedVerified++
			} else {
				st.PaidWithoutVerifiedEffect++
			}
		default:
			return out, errReportEvidence
		}
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	if asOf.IsZero() {
		return out, sql.ErrNoRows
	}
	if err = rows.Close(); err != nil {
		return out, err
	}
	for n := range out.CurrencyTotals {
		c := &out.CurrencyTotals[n]
		for j, p := range []*originalReportAmount{&c.InvoicedOriginal, &c.BookedOriginal} {
			p.Minor = sums[n][j].String()
			p.Amount, ok = originalReportDecimal(p.Minor)
			if !ok {
				return out, errReportEvidence
			}
		}
	}
	out.View, out.Coverage = originalReportV2View, originalReportV2Coverage
	out.From, out.To, out.AsOf = from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano), asOf.Format(time.RFC3339Nano)
	out.InvoiceTimeBasis, out.BookingTimeBasis, out.StatusTimeBasis = "created_at", "verified_block_inclusion", "current_at_snapshot"
	return out, tx.Commit()
}

func (s *Service) serveOriginalMerchantReportV2(c *gin.Context, from, to time.Time) {
	ctx := c.Request.Context()
	project := c.Param("project_id")
	data, err := s.readOriginalMerchantReportV2(ctx, project, from, to)
	if err == nil || errors.Is(err, errOriginalReportV2Limit) {
		if authErr := s.authorizeProject(ctx, s.db, c.Request, project); authErr != nil {
			err = authErr
		}
	}
	if _, live := s.session(c.Request, true); !live || errors.Is(err, ErrUnauthorized) {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, ErrNotFound) {
		missing(c)
		return
	}
	if ctx.Err() == nil && errors.Is(err, errOriginalReportV2Limit) {
		failure(c, http.StatusUnprocessableEntity, "report.original_currency_window_too_large")
		return
	}
	if err != nil || ctx.Err() != nil {
		unavailable(c)
		return
	}
	if !wantsMerchantReportCSV(c.Request.Header) {
		success(c, http.StatusOK, data)
		return
	}
	body, err := encodeOriginalMerchantReportV2CSV(data)
	if err != nil || ctx.Err() != nil {
		unavailable(c)
		return
	}
	c.Header("Content-Disposition", originalReportV2Disposition)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, merchantReportCSVContentType, body)
}

func encodeOriginalMerchantReportV2CSV(v originalMerchantReportV2) ([]byte, error) {
	return encodeOriginalMerchantReportCurrencyCSV(v, v.CurrencyTotals[:])
}

func encodeOriginalMerchantReportCurrencyCSV(v originalMerchantReportV2, currencies []originalReportV2Currency) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	w.UseCRLF = true
	if err := w.Write([]string{"view", "from_utc", "to_utc", "as_of_utc", "coverage", "currency", "scale",
		"invoice_time_basis", "booking_time_basis", "status_time_basis", "invoiced_count", "invoiced_minor",
		"invoiced_amount", "booked_count", "booked_minor", "booked_amount", "waiting", "expired", "cancelled",
		"booked_verified", "paid_without_verified_effect"}); err != nil {
		return nil, err
	}
	number := func(n int64) string { return strconv.FormatInt(n, 10) }
	for _, c := range currencies {
		i, b, s := c.InvoicedOriginal, c.BookedOriginal, c.IssuedOrderStatuses
		row := []string{v.View, v.From, v.To, v.AsOf, v.Coverage, c.Currency, strconv.Itoa(int(c.Scale)),
			v.InvoiceTimeBasis, v.BookingTimeBasis, v.StatusTimeBasis, number(i.Count), i.Minor, i.Amount,
			number(b.Count), b.Minor, b.Amount, number(s.Waiting), number(s.Expired), number(s.Cancelled),
			number(s.BookedVerified), number(s.PaidWithoutVerifiedEffect)}
		for _, x := range row {
			if !merchantReportCSVScalar.MatchString(x) {
				return nil, errReportEvidence
			}
		}
		if err := w.Write(row); err != nil {
			return nil, err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

const originalReportCommonView = "original_currency_v3"
const originalReportCommonDisposition = "attachment; filename=\"huetix-project-original-currency-v3.csv\""
const originalReportCommonCoverage = "saved_usd_and_manual_original_currency"

type originalMerchantReportCommon struct {
	originalMerchantReportV2
	CurrencyTotals []originalReportV2Currency `json:"currency_totals"`
}

func originalReportCommonRange(raw string) (time.Time, time.Time, bool) {
	if len(raw) > 240 {
		return time.Time{}, time.Time{}, false
	}
	q, err := url.ParseQuery(raw)
	if err != nil || len(q) != 3 || len(q["view"]) != 1 || q.Get("view") != originalReportCommonView {
		return time.Time{}, time.Time{}, false
	}
	q.Del("view")
	return reportRange(q.Encode())
}

// Keep the already-qualified network/event/effect predicates, time bases and
// bounded cohort from the old opt-in report. The new profile widens only the
// typed discriminator and carries the immutable same-project callback profile
// into the strict saved-term decoder. Keep the underlying query unchanged.
func originalReportCommonSQL() (string, bool) {
	query, ok := originalReportV2SQL()
	if !ok {
		return "", false
	}
	policy := fiatorder.ManualAmountAlgorithmV2
	v3 := orderstore.ManualFiatHistoryPaidProfile
	edits := [][2]string{
		{"AND o.amount_policy='bsc-usdt-fiat-cent-half-up-v1' AND o.start_height>0", "AND o.start_height>0"},
		{"AND v.profile='huetix-paid-v2'", "AND ((o.amount_policy='bsc-usdt-fiat-cent-half-up-v1' AND v.profile='huetix-paid-v2') OR (o.amount_policy='" + policy + "' AND v.profile='" + v3 + "'))"},
		{"AND o.amount_policy<>'bsc-usdt-fiat-cent-half-up-v1')", "AND o.amount_policy NOT IN ('bsc-usdt-fiat-cent-half-up-v1','" + policy + "'))"},
		{"THEN o.quote_observed_at END AS observed", "THEN o.quote_observed_at END AS observed,v.profile"},
		{"e.trade_id,e.recipient,e.raw,e.terms,e.base_amount,e.adjustment,e.revision,e.observed", "e.trade_id,e.recipient,e.raw,e.terms,e.base_amount,e.adjustment,e.revision,e.observed,e.profile"},
	}
	for _, edit := range edits {
		if strings.Count(query, edit[0]) != 1 {
			return "", false
		}
		query = strings.Replace(query, edit[0], edit[1], 1)
	}
	return query, true
}

func originalReportCommonMoney(e originalReportV2Entry, project string, profile sql.NullString) (fiatamount.Currency, uint8, string, bool) {
	if e.usd.Valid && e.typed.Valid && !e.typed.Bool && !e.terms.Valid && !profile.Valid {
		return fiatamount.USD, 2, e.usd.String, true
	}
	if e.usd.Valid || !e.typed.Valid || !e.typed.Bool || !e.terms.Valid || !profile.Valid ||
		!e.trade.Valid || !e.recipient.Valid || !e.raw.Valid || !e.revision.Valid || !e.observed.Valid ||
		!e.base.Valid || !e.adjustment.Valid {
		return "", 0, "", false
	}
	money, err := orderstore.ProjectSavedOriginalFiat(orderstore.SavedOriginalFiatEvidence{
		ProjectID: project, CallbackProfile: profile.String, Terms: e.terms.String,
		SourceRevision: e.revision.String, Base: e.base.String, Adjustment: e.adjustment.String,
		SourceObservedAt: e.observed.Time,
		Order: fiatorder.CheckoutRowV2{TradeID: e.trade.String, Method: fiatamount.BSCUSDTMethod, Recipient: e.recipient.String,
			PayableRaw: e.raw.String, Status: e.status.String, CreatedAt: e.created.Time, ExpiresAt: e.expires.Time},
	})
	if err != nil {
		return "", 0, "", false
	}
	return money.Currency, money.Scale, money.Minor, true
}

type originalReportCommonBucket struct {
	result originalReportV2Currency
	sum    [2]big.Int
}

func originalReportMinorAtScale(raw string, scale uint8) (string, bool) {
	if len(raw) == 0 || len(raw) > 36 || len(raw) > 1 && raw[0] == '0' || scale > 3 {
		return "", false
	}
	for i := range len(raw) {
		if raw[i] < '0' || raw[i] > '9' {
			return "", false
		}
	}
	if scale == 0 {
		return raw, true
	}
	n := int(scale)
	if len(raw) <= n {
		raw = strings.Repeat("0", n+1-len(raw)) + raw
	}
	split := len(raw) - n
	return raw[:split] + "." + raw[split:], true
}

func (s *Service) readOriginalMerchantReportCommon(ctx context.Context, project string, from, to time.Time,
	admit func(context.Context, *sql.Tx) error) (originalMerchantReportCommon, error) {
	var out originalMerchantReportCommon
	if s == nil || s.db == nil || admit == nil {
		return out, errReportEvidence
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SET LOCAL search_path TO pg_catalog, pg_temp"); err != nil {
		return out, err
	}
	if _, err = tx.ExecContext(ctx, "SET LOCAL jit=off"); err != nil {
		return out, err
	}
	if err = admit(ctx, tx); err != nil {
		return out, errReportEvidence
	}
	query, ok := originalReportCommonSQL()
	if !ok {
		return out, errReportEvidence
	}
	rows, err := tx.QueryContext(ctx, query, project, s.config.Username, from, to, originalReportV2MaxEntries+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()

	buckets := make(map[fiatamount.Currency]*originalReportCommonBucket)
	var asOf time.Time
	count := 0
	sentinel := false
	for rows.Next() {
		var e originalReportV2Entry
		var at time.Time
		var broken bool
		var profile sql.NullString
		if err = rows.Scan(&at, &broken, &e.issued, &e.effect, &e.status, &e.created, &e.expires, &e.usd, &e.typed,
			&e.trade, &e.recipient, &e.raw, &e.terms, &e.base, &e.adjustment, &e.revision, &e.observed, &profile); err != nil {
			return out, err
		}
		if broken || at.IsZero() || (!asOf.IsZero() && !asOf.Equal(at)) || sentinel {
			return out, errReportEvidence
		}
		asOf = at.UTC()
		if !e.issued.Valid {
			if count != 0 || e.effect.Valid || e.status.Valid || e.created.Valid || e.expires.Valid || e.usd.Valid ||
				e.typed.Valid || e.trade.Valid || e.recipient.Valid || e.raw.Valid || e.terms.Valid || e.base.Valid ||
				e.adjustment.Valid || e.revision.Valid || e.observed.Valid || profile.Valid {
				return out, errReportEvidence
			}
			sentinel = true
			continue
		}
		count++
		if count > originalReportV2MaxEntries {
			return out, errOriginalReportV2Limit
		}
		if !e.effect.Valid || !e.status.Valid || !e.created.Valid || !e.expires.Valid ||
			e.created.Time.IsZero() || !e.expires.Time.After(e.created.Time) || e.effect.Bool && e.status.String != "paid" {
			return out, errReportEvidence
		}
		code, scale, minor, valid := originalReportCommonMoney(e, project, profile)
		denom, known := fiatamount.LookupManualDenominationV2(code)
		if !valid || !known || denom.MinorUnits != scale || minor == "0" || len(minor) > 29+int(scale) {
			return out, errReportEvidence
		}
		if _, valid := originalReportMinorAtScale(minor, scale); !valid {
			return out, errReportEvidence
		}
		value, ok := new(big.Int).SetString(minor, 10)
		if !ok {
			return out, errReportEvidence
		}
		bucket := buckets[code]
		if bucket == nil {
			bucket = &originalReportCommonBucket{result: originalReportV2Currency{Currency: string(code), Scale: scale}}
			buckets[code] = bucket
		}
		if !e.issued.Bool {
			if !e.effect.Bool {
				return out, errReportEvidence
			}
			bucket.sum[1].Add(&bucket.sum[1], value)
			bucket.result.BookedOriginal.Count++
			continue
		}
		bucket.sum[0].Add(&bucket.sum[0], value)
		bucket.result.InvoicedOriginal.Count++
		status := &bucket.result.IssuedOrderStatuses
		switch e.status.String {
		case "waiting":
			if e.expires.Time.After(asOf) {
				status.Waiting++
			} else {
				status.Expired++
			}
		case "expired":
			status.Expired++
		case "cancelled":
			status.Cancelled++
		case "paid":
			if e.effect.Bool {
				status.BookedVerified++
			} else {
				status.PaidWithoutVerifiedEffect++
			}
		default:
			return out, errReportEvidence
		}
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return out, err
	}
	if asOf.IsZero() {
		return out, sql.ErrNoRows
	}
	out.CurrencyTotals = make([]originalReportV2Currency, 0, len(buckets))
	for _, bucket := range buckets {
		c := &bucket.result
		for j, p := range []*originalReportAmount{&c.InvoicedOriginal, &c.BookedOriginal} {
			p.Minor = bucket.sum[j].String()
			if p.Amount, ok = originalReportMinorAtScale(p.Minor, c.Scale); !ok {
				return out, errReportEvidence
			}
		}
		out.CurrencyTotals = append(out.CurrencyTotals, *c)
	}
	sort.Slice(out.CurrencyTotals, func(i, j int) bool { return out.CurrencyTotals[i].Currency < out.CurrencyTotals[j].Currency })
	out.View, out.Coverage = originalReportCommonView, originalReportCommonCoverage
	out.From, out.To, out.AsOf = from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano), asOf.Format(time.RFC3339Nano)
	out.InvoiceTimeBasis, out.BookingTimeBasis, out.StatusTimeBasis = "created_at", "verified_block_inclusion", "current_at_snapshot"
	return out, tx.Commit()
}

// OriginalMerchantReportCommonHandler is a factory for an explicitly
// selected common runtime. It does not mount or select a profile. The
// trusted startup owner must provide an admission for the selected ledger
// on the report's own read-only transaction.
func (s *Service) OriginalMerchantReportCommonHandler(admit func(context.Context, *sql.Tx) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Writer.Header().Add("Vary", "Accept")
		if s == nil || admit == nil {
			unavailable(c)
			return
		}
		// This separately mounted route must check the ordinary owner session
		// before using a report slot, just like the grouped report routes.
		if s.generation != nil {
			failure(c, http.StatusForbidden, "auth.session_expired")
			return
		}
		if _, live := s.session(c.Request, true); !live {
			failure(c, http.StatusForbidden, "auth.session_expired")
			return
		}
		merchantReportAdmission(c, func(c *gin.Context) {
			switch err := s.AuthorizeOwner(c.Request, c.Param("project_id")); {
			case errors.Is(err, ErrUnauthorized):
				// The session may have expired after the initial check.
				failure(c, http.StatusForbidden, "auth.session_expired")
				return
			case errors.Is(err, ErrNotFound):
				missing(c)
				return
			case err != nil:
				unavailable(c)
				return
			}
			from, to, ok := originalReportCommonRange(c.Request.URL.RawQuery)
			if !ok || c.Request.ContentLength != 0 || len(c.Request.TransferEncoding) != 0 {
				invalid(c)
				return
			}
			s.serveOriginalMerchantReportCommon(c, from, to, admit)
		})
	}
}

func (s *Service) serveOriginalMerchantReportCommon(c *gin.Context, from, to time.Time,
	admit func(context.Context, *sql.Tx) error) {
	ctx, project := c.Request.Context(), c.Param("project_id")
	data, err := s.readOriginalMerchantReportCommon(ctx, project, from, to, admit)
	if err == nil || errors.Is(err, errOriginalReportV2Limit) {
		if authErr := s.authorizeProject(ctx, s.db, c.Request, project); authErr != nil {
			err = authErr
		}
	}
	if _, live := s.session(c.Request, true); !live || errors.Is(err, ErrUnauthorized) {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, ErrNotFound) {
		missing(c)
		return
	}
	if ctx.Err() == nil && errors.Is(err, errOriginalReportV2Limit) {
		failure(c, http.StatusUnprocessableEntity, "report.original_currency_window_too_large")
		return
	}
	if err != nil || ctx.Err() != nil {
		unavailable(c)
		return
	}
	if !wantsMerchantReportCSV(c.Request.Header) {
		success(c, http.StatusOK, data)
		return
	}
	body, err := encodeOriginalMerchantReportCurrencyCSV(data.originalMerchantReportV2, data.CurrencyTotals)
	if err != nil || ctx.Err() != nil {
		unavailable(c)
		return
	}
	c.Header("Content-Disposition", originalReportCommonDisposition)
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, merchantReportCSVContentType, body)
}
