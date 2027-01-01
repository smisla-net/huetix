package owner

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const originalReportView = "original_currency_v1"

const originalReportCSVDisposition = "attachment; filename=\"huetix-project-original-currency-v1.csv\""

type originalReportAmount struct {
	Count  int64  `json:"count"`
	Minor  string `json:"minor"`
	Amount string `json:"amount"`
}

type originalReportStatuses struct {
	Waiting                   int64 `json:"waiting"`
	Expired                   int64 `json:"expired"`
	Cancelled                 int64 `json:"cancelled"`
	BookedVerified            int64 `json:"booked_verified"`
	PaidWithoutVerifiedEffect int64 `json:"paid_without_verified_effect"`
}

type originalMerchantReport struct {
	View                string                 `json:"view"`
	From                string                 `json:"from"`
	To                  string                 `json:"to"`
	AsOf                string                 `json:"as_of"`
	Coverage            string                 `json:"coverage"`
	Currency            string                 `json:"currency"`
	Scale               int                    `json:"scale"`
	InvoiceTimeBasis    string                 `json:"invoice_time_basis"`
	BookingTimeBasis    string                 `json:"booking_time_basis"`
	StatusTimeBasis     string                 `json:"status_time_basis"`
	InvoicedOriginal    originalReportAmount   `json:"invoiced_original"`
	BookedOriginal      originalReportAmount   `json:"booked_original"`
	IssuedOrderStatuses originalReportStatuses `json:"issued_order_statuses"`
}

func originalReportRange(raw string) (time.Time, time.Time, bool) {
	if len(raw) > 240 {
		return time.Time{}, time.Time{}, false
	}
	q, err := url.ParseQuery(raw)
	if err != nil || len(q) != 3 || len(q["view"]) != 1 || q.Get("view") != originalReportView {
		return time.Time{}, time.Time{}, false
	}
	q.Del("view")
	return reportRange(q.Encode())
}

// Admit only the ordinary pre-typed stock 16/17 profiles. A deployed runtime
// has already checked the full migration ledger at startup. The additional
// shape check is intentional: a tagged/manual/partial typed alteration must
// never turn an original RUB price into a USD amount on an owner read.
const originalReportProfileSQL = `
WITH allowed(version, name) AS (VALUES
 (1,'projects'),(2,'orders'),(3,'scanner'),(4,'settlement'),(5,'delivery'),
 (6,'ton-native'),(7,'ton-usdt'),(8,'bsc-usdc'),(9,'bsc-usdc-issuance'),
 (10,'bsc-native-bnb-observation'),(11,'bsc-native-bnb-settlement'),(12,'bsc-native-bnb-issuance'),
 (13,'tron-pilot'),(14,'ethereum-token-pilot'),(15,'ethereum-token-usdc'),
 (16,'ethereum-native-plain'),(17,'ethereum-native-delegated')
), ledger AS (SELECT count(*) AS n, max(m.version) AS hi,
   bool_and(a.name IS NOT NULL AND m.runtime_role=current_user) AS exact
 FROM huetix_m0.schema_migrations m LEFT JOIN allowed a ON (a.version,a.name)=(m.version,m.name))
SELECT CASE WHEN n IN (16,17) AND hi=n AND exact AND
  NOT EXISTS(SELECT FROM pg_catalog.pg_attribute
   WHERE attrelid='huetix_m0.orders'::pg_catalog.regclass AND NOT attisdropped
     AND attname IN ('fixed_fiat_terms_v1','fixed_fiat_callback_version')) AND
  pg_catalog.to_regclass('huetix_m0.fixed_fiat_callback_versions') IS NULL AND
  (pg_catalog.to_regclass('huetix_m0.eth_delegated_positive') IS NOT NULL)=(n=17) AND
  (pg_catalog.to_regclass('huetix_m0.eth_delegated_fact') IS NOT NULL)=(n=17) AND
  (pg_catalog.to_regclass('huetix_m0.eth_delegated_disposition') IS NOT NULL)=(n=17)
 THEN n ELSE 0 END FROM ledger
`

const originalReportAggregation = `
), known_usd(method, policy) AS (VALUES
 ('usdt.bep20','m0-usdt-cent-allocation-v1'),('usdt.bep20','legacy-half-up18'),
 ('usdc.bep20','m0-usdc-cent-allocation-v1'),('bsc.bnb','bsc-bnb-rounded-up-reserve-v1'),
 ('ton.gram','ton-invoice-exact-v1'),('usdt.ton','ton-invoice-exact-v1'),
 ('usdt.trc20','tron-asset-cent-allocation-v1'),('tron.trx','tron-asset-cent-allocation-v1'),
 ('usdt.erc20','ethereum-token-cent-allocation-v1'),('usdc.erc20','ethereum-token-cent-allocation-v1'),
 ('ethereum.eth','ethereum-native-micro-allocation-v1')
), saved_effects AS (
 SELECT DISTINCT trade_id FROM facts
), relevant AS (
 -- Build two independent windows. Older invoices can have a booking in this
 -- period, while later confirmation does not remove invoices from the cohort.
 SELECT o.trade_id, o.method, o.amount_policy, o.status, o.expires_at, o.price_usd, true AS issued,
        e.trade_id IS NOT NULL AS has_effect
 FROM project_scope p JOIN huetix_m0.orders o ON o.project_id=p.id
 LEFT JOIN saved_effects e ON e.trade_id=o.trade_id
 WHERE o.created_at >= $3::timestamptz AND o.created_at < $4::timestamptz
 UNION ALL
 SELECT o.trade_id, o.method, o.amount_policy, o.status, o.expires_at, o.price_usd, false, true
 FROM project_scope p JOIN huetix_m0.orders o ON o.project_id=p.id
 JOIN facts f ON f.trade_id=o.trade_id
 WHERE f.included_epoch >= extract(epoch FROM $3::timestamptz)
   AND f.included_epoch < extract(epoch FROM $4::timestamptz)
), nominal AS (
 SELECT r.issued, r.has_effect, r.status, r.expires_at,
   CASE WHEN k.method IS NOT NULL AND r.price_usd >= 0.01 AND r.price_usd < 1e29::numeric
           AND r.price_usd = trunc(r.price_usd,2)
        THEN r.price_usd * 100 END AS minor
 FROM relevant r LEFT JOIN known_usd k ON (k.method,k.policy)=(r.method,r.amount_policy)
), summary AS (
 SELECT count(*) FILTER (WHERE issued) issued_count,
        count(*) FILTER (WHERE NOT issued) booked_count,
        trunc(coalesce(sum(minor) FILTER (WHERE issued),0))::text AS issued_minor,
        trunc(coalesce(sum(minor) FILTER (WHERE NOT issued),0))::text AS booked_minor,
        count(*) FILTER (WHERE issued AND status='waiting' AND expires_at>transaction_timestamp()) waiting,
        count(*) FILTER (WHERE issued AND (status='expired' OR
                         (status='waiting' AND expires_at<=transaction_timestamp()))) expired,
        count(*) FILTER (WHERE issued AND status='cancelled') cancelled,
        count(*) FILTER (WHERE issued AND status='paid' AND has_effect) booked,
        count(*) FILTER (WHERE issued AND status='paid' AND NOT has_effect) paid_unverified,
        count(*) FILTER (WHERE minor IS NULL) bad_money
 FROM nominal
)
SELECT transaction_timestamp(), issued_count, issued_minor, booked_count, booked_minor,
       waiting, expired, cancelled, booked, paid_unverified,
       (bad_money<>0) OR (`

// Reuse the exact ordinary canonical effects CTE and its whole-history
// integrity check. Static anchors describe the existing SQL; they are never
// sourced from a request. An upstream shape change fails this opt-in closed.
// The legacy SQL bytes, selection, response and CSV path are untouched.
func originalReportSQL(delegated bool) (string, bool) {
	const (
		totalAnchor     = "\n), totals AS (\n"
		tradeAnchor     = "\n    SELECT o.method, o.status,"
		evidenceAnchor  = "\n    EXISTS(SELECT 1 FROM identity_conflict)"
		suffix          = "\nFROM project_scope p LEFT JOIN totals ON true ORDER BY totals.method;\n"
		delegatedMarker = "-- OPTIONAL_DELEGATED_EVIDENCE"
	)
	if strings.Count(merchantReportSQL, totalAnchor) != 1 || strings.Count(merchantReportSQL, tradeAnchor) != 1 ||
		strings.Count(merchantReportSQL, evidenceAnchor) != 1 || !strings.HasSuffix(merchantReportSQL, suffix) {
		return "", false
	}
	prefix, tail, _ := strings.Cut(merchantReportSQL, totalAnchor)
	_, guard, ok := strings.Cut(tail, evidenceAnchor)
	if !ok || !strings.HasSuffix(guard, suffix) || strings.Count(prefix, delegatedMarker) != 1 ||
		!strings.Contains(prefix, tradeAnchor) {
		return "", false
	}
	prefix = strings.Replace(prefix, tradeAnchor, "\n    SELECT o.trade_id, o.method, o.status,", 1)
	if delegated {
		prefix = strings.Replace(prefix, delegatedMarker, merchantReportDelegated, 1)
	}
	guard = strings.TrimSuffix(guard, suffix)
	return prefix + originalReportAggregation + strings.TrimSpace(evidenceAnchor) + guard +
		")\nFROM project_scope CROSS JOIN summary;", true
}

func originalReportDecimal(minor string) (string, bool) {
	if len(minor) > 64 {
		return "", false
	}
	decimal, ok := reportDecimal(minor, 2)
	if !ok {
		return "", false
	}
	whole, fraction, _ := strings.Cut(decimal, ".")
	return whole + "." + fraction + strings.Repeat("0", 2-len(fraction)), true
}

func (s *Service) readOriginalMerchantReport(ctx context.Context, project string, from, to time.Time) (originalMerchantReport, error) {
	result := originalMerchantReport{
		View: originalReportView, From: from.Format(time.RFC3339Nano), To: to.Format(time.RFC3339Nano),
		Coverage: "legacy_usd_saved_original", Currency: "USD", Scale: 2,
		InvoiceTimeBasis: "created_at", BookingTimeBasis: "verified_block_inclusion", StatusTimeBasis: "current_at_snapshot",
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SET LOCAL jit=off"); err != nil {
		return result, err
	}
	var version int
	if err := tx.QueryRowContext(ctx, originalReportProfileSQL).Scan(&version); err != nil {
		return result, err
	}
	if version != 16 && version != 17 {
		return result, errReportEvidence
	}
	query, ok := originalReportSQL(version == 17)
	if !ok {
		return result, errReportEvidence
	}
	var bad bool
	var asOf time.Time
	inv, booked, st := &result.InvoicedOriginal, &result.BookedOriginal, &result.IssuedOrderStatuses
	err = tx.QueryRowContext(ctx, query, project, s.config.Username, from, to).
		Scan(&asOf, &inv.Count, &inv.Minor, &booked.Count, &booked.Minor, &st.Waiting, &st.Expired,
			&st.Cancelled, &st.BookedVerified, &st.PaidWithoutVerifiedEffect, &bad)
	if err != nil {
		return result, err
	}
	if bad || asOf.IsZero() || inv.Count < 0 || booked.Count < 0 {
		return result, errReportEvidence
	}
	remaining := inv.Count
	for _, n := range []int64{st.Waiting, st.Expired, st.Cancelled, st.BookedVerified, st.PaidWithoutVerifiedEffect} {
		if n < 0 || n > remaining {
			return result, errReportEvidence
		}
		remaining -= n
	}
	if remaining != 0 || (inv.Count == 0) != (inv.Minor == "0") || (booked.Count == 0) != (booked.Minor == "0") {
		return result, errReportEvidence
	}
	inv.Amount, ok = originalReportDecimal(inv.Minor)
	if !ok {
		return result, errReportEvidence
	}
	booked.Amount, ok = originalReportDecimal(booked.Minor)
	if !ok {
		return result, errReportEvidence
	}
	result.AsOf = asOf.UTC().Format(time.RFC3339Nano)
	return result, tx.Commit()
}

func (s *Service) serveOriginalMerchantReport(c *gin.Context, from, to time.Time) {
	ctx := c.Request.Context()
	project := c.Param("project_id")
	data, err := s.readOriginalMerchantReport(ctx, project, from, to)
	// Same admission, owner authorization recheck, and fail-closed response
	// envelope as the ordinary report. No partial CSV on any read failure.
	if err == nil {
		err = s.authorizeProject(ctx, s.db, c.Request, project)
	}
	if _, live := s.session(c.Request, true); !live || errors.Is(err, ErrUnauthorized) {
		failure(c, http.StatusForbidden, "auth.session_expired")
		return
	}
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, ErrNotFound) {
		missing(c)
		return
	}
	if err != nil || ctx.Err() != nil {
		unavailable(c)
		return
	}
	if wantsMerchantReportCSV(c.Request.Header) {
		body, err := encodeOriginalMerchantReportCSV(data)
		if err != nil || ctx.Err() != nil {
			unavailable(c)
			return
		}
		c.Header("Content-Disposition", originalReportCSVDisposition)
		c.Header("X-Content-Type-Options", "nosniff")
		c.Data(http.StatusOK, merchantReportCSVContentType, body)
		return
	}
	success(c, http.StatusOK, data)
}

func encodeOriginalMerchantReportCSV(data originalMerchantReport) ([]byte, error) {
	i, b, s := data.InvoicedOriginal, data.BookedOriginal, data.IssuedOrderStatuses
	number := func(n int64) string { return strconv.FormatInt(n, 10) }
	row := []string{data.View, data.From, data.To, data.AsOf, data.Coverage, data.Currency, strconv.Itoa(data.Scale),
		data.InvoiceTimeBasis, data.BookingTimeBasis, data.StatusTimeBasis, number(i.Count), i.Minor, i.Amount,
		number(b.Count), b.Minor, b.Amount, number(s.Waiting), number(s.Expired), number(s.Cancelled),
		number(s.BookedVerified), number(s.PaidWithoutVerifiedEffect)}
	for _, value := range row {
		if !merchantReportCSVScalar.MatchString(value) {
			return nil, errReportEvidence
		}
	}
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	w.UseCRLF = true
	if err := w.Write([]string{"view", "from_utc", "to_utc", "as_of_utc", "coverage", "currency", "scale",
		"invoice_time_basis", "booking_time_basis", "status_time_basis", "invoiced_count", "invoiced_minor",
		"invoiced_amount", "booked_count", "booked_minor", "booked_amount", "waiting", "expired", "cancelled",
		"booked_verified", "paid_without_verified_effect"}); err != nil {
		return nil, err
	}
	if err := w.Write(row); err != nil {
		return nil, err
	}
	w.Flush()
	return buf.Bytes(), w.Error()
}
