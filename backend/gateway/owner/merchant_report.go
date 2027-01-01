package owner

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

//go:embed merchant_report.sql
var merchantReportSQL string

// Stock migration 17 is optional. Never require its tables on schema 16.
const merchantReportDelegated = `
        UNION ALL
        SELECT pos.raw, f.block_time::numeric
        FROM huetix_m0.eth_delegated_positive pos
        JOIN huetix_m0.eth_delegated_fact f ON (f.tx_id,f.trade_id,f.project_id,f.raw)=(pos.tx_id,pos.trade_id,pos.project_id,pos.raw)
        WHERE o.method='ethereum.eth' AND (pos.tx_id,pos.trade_id,pos.project_id)=(e.eth_delegated_tx_id,o.trade_id,p.id)
            AND f.enrollment_id=o.eth_delegated_enrollment_id AND pos.recipient_hex=o.eth_recipient_hex
            AND EXISTS (SELECT 1 FROM huetix_m0.eth_delegated_disposition r
                WHERE r.tx_id=pos.tx_id AND r.disposition='booked'
                  AND (r.paid_event_id,r.project_id,r.trade_id)=(e.event_id,p.id,o.trade_id))
`

var errReportEvidence = errors.New("incomplete report evidence")

type reportRail struct {
	network, asset string
	decimals       int
}

var reportRails = map[string]reportRail{
	"usdt.bep20":   {"bsc", "USDT", 18},
	"usdc.bep20":   {"bsc", "USDC", 18},
	"bsc.bnb":      {"bsc", "BNB", 18},
	"ton.gram":     {"ton", "GRAM", 9},
	"usdt.ton":     {"ton", "USDT", 6},
	"usdt.trc20":   {"tron", "USDT", 6},
	"tron.trx":     {"tron", "TRX", 6},
	"usdt.erc20":   {"ethereum", "USDT", 6},
	"usdc.erc20":   {"ethereum", "USDC", 6},
	"ethereum.eth": {"ethereum", "ETH", 18},
}

type reportTotal struct {
	Method         string `json:"method"`
	Network        string `json:"network"`
	Asset          string `json:"asset"`
	Decimals       int    `json:"decimals"`
	InvoiceCount   int64  `json:"invoice_count"`
	InvoicedAtomic string `json:"invoiced_atomic"`
	InvoicedAmount string `json:"invoiced_amount"`
	PaymentCount   int64  `json:"payment_count"`
	PaidAtomic     string `json:"paid_atomic"`
	PaidAmount     string `json:"paid_amount"`
}

type merchantReportData struct {
	From                      string        `json:"from"`
	To                        string        `json:"to"`
	InvoiceTimeBasis          string        `json:"invoice_time_basis"`
	PaymentTimeBasis          string        `json:"payment_time_basis"`
	Coverage                  string        `json:"coverage"`
	Excludes                  []string      `json:"excludes"`
	DelegatedEthereumEvidence bool          `json:"delegated_ethereum_evidence"`
	Totals                    []reportTotal `json:"totals"`
}

func reportRange(raw string) (time.Time, time.Time, bool) {
	values, err := url.ParseQuery(raw)
	if err != nil || len(raw) > 192 || len(values) != 2 || len(values["from"]) != 1 || len(values["to"]) != 1 {
		return time.Time{}, time.Time{}, false
	}
	parse := func(value string) (time.Time, bool) {
		at, e := time.Parse(time.RFC3339Nano, value)
		// PostgreSQL timestamps have microsecond precision. Reject inputs
		// which would round across a boundary, and require canonical UTC.
		return at, e == nil && at.UTC().Format(time.RFC3339Nano) == value && at.Nanosecond()%1000 == 0
	}
	from, okFrom := parse(values.Get("from"))
	to, okTo := parse(values.Get("to"))
	return from, to, okFrom && okTo && to.After(from) && to.Sub(from) <= 31*24*time.Hour
}

func reportDecimal(raw string, precision int) (string, bool) {
	if raw == "" || (len(raw) > 1 && raw[0] == '0') || precision < 1 || precision > 18 {
		return "", false
	}
	for i := range len(raw) {
		if raw[i] < '0' || raw[i] > '9' {
			return "", false
		}
	}
	value := raw
	if len(value) <= precision {
		value = strings.Repeat("0", precision+1-len(value)) + value
	}
	split := len(value) - precision
	fraction := strings.TrimRight(value[split:], "0")
	if fraction == "" {
		return value[:split], true
	}
	return value[:split] + "." + fraction, true
}

func (s *Service) merchantReport(c *gin.Context) {
	c.Writer.Header().Add("Vary", "Accept")
	merchantReportAdmission(c, s.merchantReportInScope)
}

func (s *Service) merchantReportInScope(c *gin.Context) {
	if !s.ownsProject(c) {
		return
	}
	if from, to, ok := originalReportV2Range(c.Request.URL.RawQuery); ok {
		if c.Request.ContentLength != 0 || len(c.Request.TransferEncoding) != 0 {
			invalid(c)
			return
		}
		s.serveOriginalMerchantReportV2(c, from, to)
		return
	}
	if from, to, ok := originalReportRange(c.Request.URL.RawQuery); ok {
		if c.Request.ContentLength != 0 || len(c.Request.TransferEncoding) != 0 {
			invalid(c)
			return
		}
		s.serveOriginalMerchantReport(c, from, to)
		return
	}
	from, to, ok := reportRange(c.Request.URL.RawQuery)
	if !ok {
		invalid(c)
		return
	}
	ctx := c.Request.Context()
	project := c.Param("project_id")
	data, err := s.readMerchantReport(ctx, project, from, to)
	// Recheck both authorization boundaries after an aggregate can have
	// waited on storage. A stale owner session must never get financial data.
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
		// Nothing is written until the whole export is known valid. Failed
		// reports use the same JSON errors and never look like a download.
		body, err := encodeMerchantReportCSV(data)
		if err != nil || ctx.Err() != nil {
			unavailable(c)
			return
		}
		c.Header("Content-Disposition", merchantReportCSVDisposition)
		c.Header("X-Content-Type-Options", "nosniff")
		c.Data(http.StatusOK, merchantReportCSVContentType, body)
		return
	}
	success(c, http.StatusOK, data)
}

func (s *Service) readMerchantReport(ctx context.Context, project string, from, to time.Time) (merchantReportData, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return merchantReportData{}, err
	}
	defer tx.Rollback()
	query, delegated, err := prepareMerchantReport(ctx, tx)
	if err != nil {
		return merchantReportData{}, err
	}
	data, err := readMerchantReportSnapshot(ctx, tx, query, delegated, project, s.config.Username, from, to)
	if err != nil {
		return data, err
	}
	return data, tx.Commit()
}

func prepareMerchantReport(ctx context.Context, tx *sql.Tx) (string, bool, error) {
	// This wide evidence query can spend most of a narrow report compiling
	// JIT code. Limit this choice to the existing read-only report snapshot;
	// pooled connections and payment transactions keep their prior setting.
	if _, err := tx.ExecContext(ctx, "SET LOCAL jit=off"); err != nil {
		return "", false, err
	}
	var positive, fact, disposition bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('huetix_m0.eth_delegated_positive') IS NOT NULL,
		to_regclass('huetix_m0.eth_delegated_fact') IS NOT NULL,
		to_regclass('huetix_m0.eth_delegated_disposition') IS NOT NULL`).Scan(&positive, &fact, &disposition); err != nil {
		return "", false, err
	}
	if positive != fact || fact != disposition {
		return "", false, errReportEvidence
	}
	sqlText := merchantReportSQL
	if positive {
		sqlText = strings.Replace(sqlText, "-- OPTIONAL_DELEGATED_EVIDENCE", merchantReportDelegated, 1)
	}
	return sqlText, positive, nil
}

const reportCoverage = "simple_m0_linked_finalized_effects"

func readMerchantReportSnapshot(ctx context.Context, tx *sql.Tx, query string, delegated bool, project, username string, from, to time.Time) (merchantReportData, error) {
	data := merchantReportData{
		From: from.Format(time.RFC3339Nano), To: to.Format(time.RFC3339Nano),
		InvoiceTimeBasis: "created_at", PaymentTimeBasis: "verified_block_inclusion",
		Coverage: reportCoverage, DelegatedEthereumEvidence: delegated,
		Excludes: []string{"legacy_installations", "manual_marks_without_payment_effect", "unmatched_transfers"},
		Totals:   []reportTotal{},
	}
	rows, err := tx.QueryContext(ctx, query, project, username, from, to)
	if err != nil {
		return data, err
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		found = true
		var method sql.NullString
		var t reportTotal
		var broken bool
		if err = rows.Scan(&method, &t.InvoiceCount, &t.PaymentCount, &t.InvoicedAtomic, &t.PaidAtomic, &broken); err != nil {
			return data, err
		}
		if broken {
			return data, errReportEvidence
		}
		if !method.Valid {
			continue
		}
		rail, known := reportRails[method.String]
		if !known || t.InvoiceCount < 0 || t.PaymentCount < 0 {
			return data, errReportEvidence
		}
		t.Method, t.Network, t.Asset, t.Decimals = method.String, rail.network, rail.asset, rail.decimals
		var invoiceOK, paymentOK bool
		t.InvoicedAmount, invoiceOK = reportDecimal(t.InvoicedAtomic, rail.decimals)
		t.PaidAmount, paymentOK = reportDecimal(t.PaidAtomic, rail.decimals)
		if !invoiceOK || !paymentOK {
			return data, errReportEvidence
		}
		data.Totals = append(data.Totals, t)
	}
	if err = rows.Err(); err != nil {
		return data, err
	}
	if !found {
		return data, sql.ErrNoRows
	}
	return data, nil
}
