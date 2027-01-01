package owner

import (
	"cmp"
	"context"
	"database/sql"
	"math"
	"math/big"
	"slices"
	"strings"
)

type overviewReceiptDay struct {
	Day          string `json:"day"`
	Method       string `json:"method"`
	PaymentCount int64  `json:"payment_count"`
	PaidAtomic   string `json:"paid_atomic"`
}

type overviewDayKey struct{ day, method string }

type overviewDayTotals struct {
	count int64
	atoms *big.Int
}

// Reuse the merchant report's complete evidence checks and per-rail facts. The
// same grouping pass produces method totals and a daily confirmed-receipt split.
func workspaceDailyReportQuery(merchantQuery string) (string, error) {
	evidence, _, ok := strings.Cut(merchantQuery, "), totals AS (")
	if !ok {
		return "", errReportEvidence
	}
	return evidence + `
), amounts AS (
    SELECT o.method,o.payable_raw AS raw,false AS paid,NULL::date AS day
    FROM project_scope p JOIN huetix_m0.orders o ON o.project_id=p.id
    WHERE o.created_at >= $3::timestamptz AND o.created_at < $4::timestamptz
    UNION ALL
    SELECT method,raw,true,date '1970-01-01' + floor(included_epoch/86400)::integer
    FROM facts
    WHERE included_epoch >= extract(epoch FROM $3::timestamptz) AND included_epoch < extract(epoch FROM $4::timestamptz)
), totals AS (
    SELECT method, day,
        count(*) FILTER (WHERE NOT paid) AS invoices, count(*) FILTER (WHERE paid) AS payments,
        trunc(coalesce(sum(raw) FILTER (WHERE NOT paid),0))::text AS issued,
        trunc(coalesce(sum(raw) FILTER (WHERE paid),0))::text AS received
    FROM amounts GROUP BY GROUPING SETS ((method),(method,day)) HAVING GROUPING(day)=1 OR day IS NOT NULL
)
SELECT t.method, to_char(t.day, 'YYYY-MM-DD'), coalesce(t.invoices,0), coalesce(t.payments,0),
    coalesce(t.issued,'0'), coalesce(t.received,'0'),
    EXISTS(SELECT 1 FROM identity_conflict) OR EXISTS(SELECT 1 FROM facts WHERE linked_rows<>1 OR status<>'paid' OR raw IS NULL OR raw<=0 OR raw<>payable_raw
        OR included_epoch IS NULL OR included_epoch<=0 OR included_epoch='Infinity'::numeric)
FROM project_scope p LEFT JOIN totals t ON true
ORDER BY t.method,t.day NULLS FIRST`, nil
}

// The UTXO outbox binds immutable matched observations to their invoice.
const workspaceUTXOReport = `
WITH amounts AS (
 SELECT i.method,i.atoms,false paid,NULL::date AS day FROM huetix_utxo.invoices i
 WHERE i.project_id=$1 AND i.network IN ('bitcoin:main','litecoin:main')
   AND i.created_at>=$2 AND i.created_at<$3
 UNION ALL
 SELECT i.method,a.atoms,true,(a.block_time AT TIME ZONE 'UTC')::date FROM huetix_utxo.callback_outbox o
 JOIN huetix_utxo.observations a USING(network,txid,vout,trade_id)
 JOIN huetix_utxo.invoices i ON (i.trade_id,i.project_id,i.network,i.script,i.atoms)=(o.trade_id,o.project_id,a.network,a.script,a.atoms)
 WHERE o.project_id=$1 AND a.network IN ('bitcoin:main','litecoin:main')
   AND a.block_time>=$2 AND a.block_time<$3
)
SELECT method,to_char(day,'YYYY-MM-DD'),count(*) FILTER(WHERE NOT paid),count(*) FILTER(WHERE paid),
 coalesce(sum(atoms) FILTER(WHERE NOT paid),0)::text,coalesce(sum(atoms) FILTER(WHERE paid),0)::text,false
FROM amounts GROUP BY GROUPING SETS ((method),(method,day))
HAVING GROUPING(day)=1 OR day IS NOT NULL
ORDER BY method,day NULLS FIRST`

func collectWorkspaceReport(ctx context.Context, tx *sql.Tx, query string, utxo bool, days map[overviewDayKey]overviewDayTotals, ids []string, args ...any) (map[string][]reportTotal, error) {
	// Run the unchanged proof for each tenant in one server round trip. No
	// customer input is inserted into SQL. Both templates bind the project at $1.
	query = `SELECT tenant.id,result.* FROM unnest($1::text[]) AS tenant(id) CROSS JOIN LATERAL (` + strings.ReplaceAll(query, "$1", "tenant.id") + `) result`
	args = append([]any{ids}, args...)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	totals := make(map[string][]reportTotal, len(ids))
	for rows.Next() {
		var id string
		var method, day sql.NullString
		var item reportTotal
		var broken bool
		if err := rows.Scan(&id, &method, &day, &item.InvoiceCount, &item.PaymentCount, &item.InvoicedAtomic, &item.PaidAtomic, &broken); err != nil {
			return nil, err
		}
		if broken {
			return nil, errReportEvidence
		}
		if !method.Valid {
			totals[id] = []reportTotal{}
			continue
		}
		rail, known := reportRails[method.String]
		if utxo {
			rail, known = workspaceUTXORail(method.String)
		}
		if !known || item.InvoiceCount < 0 || item.PaymentCount < 0 {
			return nil, errReportEvidence
		}
		item.Method, item.Network, item.Asset, item.Decimals = method.String, rail.network, rail.asset, rail.decimals
		var issued, paid bool
		item.InvoicedAmount, issued = reportDecimal(item.InvoicedAtomic, item.Decimals)
		item.PaidAmount, paid = reportDecimal(item.PaidAtomic, item.Decimals)
		if !issued || !paid {
			return nil, errReportEvidence
		}
		if !day.Valid {
			totals[id] = append(totals[id], item)
			continue
		}
		key := overviewDayKey{day.String, item.Method}
		total := days[key]
		if item.InvoiceCount != 0 || item.PaymentCount <= 0 || total.count > math.MaxInt64-item.PaymentCount {
			return nil, errReportEvidence
		}
		atoms, ok := new(big.Int).SetString(item.PaidAtomic, 10)
		if !ok || atoms.Sign() <= 0 {
			return nil, errReportEvidence
		}
		if total.atoms != nil {
			atoms.Add(atoms, total.atoms)
		}
		days[key] = overviewDayTotals{total.count + item.PaymentCount, atoms}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(totals) != len(ids) && !utxo {
		return nil, sql.ErrNoRows
	}
	return totals, nil
}

func workspaceUTXORail(method string) (reportRail, bool) {
	switch method {
	case "bitcoin.btc":
		return reportRail{"btc", "BTC", 8}, true
	case "litecoin.ltc":
		return reportRail{"ltc", "LTC", 8}, true
	default:
		return reportRail{}, false
	}
}

func workspaceDailyRows(days map[overviewDayKey]overviewDayTotals) []overviewReceiptDay {
	result := make([]overviewReceiptDay, 0, len(days))
	for key, total := range days {
		result = append(result, overviewReceiptDay{key.day, key.method, total.count, total.atoms.String()})
	}
	slices.SortFunc(result, func(a, b overviewReceiptDay) int {
		if dayOrder := cmp.Compare(a.Day, b.Day); dayOrder != 0 {
			return dayOrder
		}
		return cmp.Compare(a.Method, b.Method)
	})
	return result
}
