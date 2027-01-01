package owner

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/gin-gonic/gin"
)

type workspaceOverviewOrder struct {
	Project          string `json:"project"`
	Name             string `json:"name"`
	Trade            string `json:"trade"`
	Method           string `json:"method"`
	Amount           string `json:"amount"`
	Money            string `json:"money,omitempty"`
	OriginalCurrency bool   `json:"original_currency,omitempty"`
	State            string `json:"state"`
	At               string `json:"at"`
}

type workspaceActivity struct {
	Recent   []workspaceOverviewOrder `json:"recent"`
	Waiting  string                   `json:"waiting"`
	LastPaid *workspaceOverviewOrder  `json:"last_paid"`
}

const overviewPayable = `CASE
     WHEN o.method='usdt.bep20' THEN o.payable_usdt
     WHEN o.method='usdc.bep20' THEN o.usdc_payable_amount
     WHEN o.method='bsc.bnb' THEN o.bnb_payable_amount
     WHEN o.method IN ('ton.gram','usdt.ton') THEN o.ton_payable_amount
     WHEN o.method IN ('tron.trx','usdt.trc20') THEN o.tron_amount
     WHEN o.method IN ('ethereum.eth','usdt.erc20','usdc.erc20') THEN o.eth_amount
     ELSE NULL
    END`

func workspaceOverviewActivitySQL(delegated bool) string {
	booked := bookedTimeSQL()
	if delegated {
		booked = BookedTimeInstalledSQL()
	}
	return `

WITH projects AS (SELECT id,name FROM huetix_m0.projects WHERE owner_username=$1),
  present AS (SELECT statement_timestamp() at),
  pending AS (
   SELECT (
    (SELECT count(*) FROM projects p JOIN huetix_m0.orders o ON o.project_id=p.id
     WHERE o.status='waiting' AND o.expires_at>(SELECT at FROM present) AND o.price_usd IS NOT NULL) +
    (SELECT count(*) FROM projects p JOIN huetix_utxo.invoices i ON i.project_id=p.id
     LEFT JOIN huetix_utxo.cursor c USING(network)
     WHERE i.network IN ('bitcoin:main','litecoin:main')
      AND NOT EXISTS(SELECT FROM huetix_utxo.callback_outbox b WHERE b.trade_id=i.trade_id AND b.project_id=p.id)
      AND (c.height IS NULL OR c.height<i.last_eligible_height OR EXISTS(
       SELECT FROM huetix_utxo.observations v WHERE v.trade_id=i.trade_id AND v.height>i.after_height AND v.height<=i.last_eligible_height)))
   )::text AS waiting
  ),
  ordinary AS (
   SELECT p.id project,p.name,o.trade_id,o.method,o.amount,o.money,o.state,o.created_at
   FROM projects p CROSS JOIN LATERAL (
    SELECT o.trade_id,o.method,` + overviewPayable + `::text amount,
    o.price_usd::text money, CASE WHEN o.status='waiting' AND o.expires_at<=(SELECT at FROM present) THEN 'expired' ELSE o.status END state,
    o.created_at FROM huetix_m0.orders o WHERE o.project_id=p.id AND o.price_usd IS NOT NULL
    ORDER BY o.created_at DESC,o.trade_id DESC LIMIT 8
   ) o
  ), coins AS (
   SELECT p.id project,p.name,o.trade_id,o.method,(o.atoms/100000000.00000000)::text amount,
    o.price_usd::text money,CASE WHEN EXISTS(SELECT FROM huetix_utxo.callback_outbox b WHERE b.trade_id=o.trade_id AND b.project_id=p.id) THEN 'paid'
    WHEN c.height>=o.last_eligible_height AND NOT EXISTS(
     SELECT FROM huetix_utxo.observations v WHERE v.trade_id=o.trade_id AND v.height>o.after_height AND v.height<=o.last_eligible_height)
     THEN 'expired' ELSE 'waiting' END state,o.created_at
   FROM projects p CROSS JOIN LATERAL (
    SELECT * FROM huetix_utxo.invoices i WHERE i.project_id=p.id AND i.network IN ('bitcoin:main','litecoin:main')
    ORDER BY i.created_at DESC,i.trade_id DESC LIMIT 8
   ) o LEFT JOIN huetix_utxo.cursor c ON o.network=c.network
  ), recent AS (
   SELECT project,name,trade_id,method,trim_scale(amount::numeric)::text amount,money,state,created_at
   FROM (SELECT * FROM ordinary UNION ALL SELECT * FROM coins) rows
   WHERE amount IS NOT NULL ORDER BY created_at DESC,trade_id DESC LIMIT 8
  ), confirmed AS (
   SELECT p.id project,p.name,o.trade_id,o.method,` + overviewPayable + ` amount,
    o.price_usd::text money,` + booked + ` included
   FROM projects p JOIN huetix_m0.orders o ON o.project_id=p.id
   WHERE o.status='paid' AND (o.price_usd IS NOT NULL OR
    (o.method='usdt.bep20' AND o.fixed_fiat_terms_v1 IS NOT NULL))
   UNION ALL
   SELECT p.id,p.name,i.trade_id,i.method,i.atoms/100000000.00000000,i.price_usd::text,a.block_time
   FROM projects p JOIN huetix_utxo.callback_outbox b ON b.project_id=p.id
   JOIN huetix_utxo.observations a ON (a.network,a.txid,a.vout,a.trade_id)=(b.network,b.txid,b.vout,b.trade_id)
   JOIN huetix_utxo.invoices i ON (i.trade_id,i.project_id,i.network,i.script,i.atoms)=(b.trade_id,b.project_id,a.network,a.script,a.atoms)
   WHERE a.network IN ('bitcoin:main','litecoin:main') AND i.price_usd IS NOT NULL
    AND a.height>i.after_height AND a.height<=i.last_eligible_height
  ), latest AS (
   SELECT * FROM confirmed WHERE amount IS NOT NULL ORDER BY included DESC NULLS LAST,trade_id DESC LIMIT 1
  ), activity AS (
   SELECT false payment,r.* FROM recent r
   UNION ALL
   SELECT true,project,name,trade_id,method,trim_scale(amount)::text,money,'paid',included FROM latest WHERE included IS NOT NULL
  )
SELECT p.waiting,coalesce(r.payment,false),r.project,r.name,r.trade_id,r.method,r.amount,r.money,r.state,r.created_at
FROM pending p LEFT JOIN activity r ON true
ORDER BY r.created_at DESC,r.trade_id DESC`
}

// The eight most recently issued invoices and the latest verified receipt
// have different time bases. Read both from one authorized snapshot.
func (s *Service) readWorkspaceActivity(ctx context.Context) (workspaceActivity, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return workspaceActivity{}, err
	}
	defer tx.Rollback()
	_, delegated, err := prepareMerchantReport(ctx, tx)
	if err != nil {
		return workspaceActivity{}, err
	}
	projects, err := overviewReportProjects(ctx, tx, s.config.Username, "")
	if err != nil {
		return workspaceActivity{}, err
	}
	rows, err := tx.QueryContext(ctx, workspaceOverviewActivitySQL(delegated), s.config.Username)
	if err != nil {
		return workspaceActivity{}, err
	}
	defer rows.Close()
	data := workspaceActivity{Recent: make([]workspaceOverviewOrder, 0, 8)}
	for rows.Next() {
		var project, name, trade, method, amount, money, state sql.NullString
		var at sql.NullTime
		var payment bool
		if err := rows.Scan(&data.Waiting, &payment, &project, &name, &trade, &method, &amount, &money, &state, &at); err != nil {
			return workspaceActivity{}, err
		}
		if !project.Valid {
			continue
		}
		if !name.Valid || !trade.Valid || !method.Valid || !amount.Valid || (!money.Valid && (!payment || method.String != "usdt.bep20")) || !state.Valid || !at.Valid {
			return workspaceActivity{}, errReportEvidence
		}
		row := workspaceOverviewOrder{
			Project: project.String, Name: name.String, Trade: trade.String, Method: method.String,
			Amount: amount.String, Money: money.String, OriginalCurrency: !money.Valid, State: state.String, At: at.Time.UTC().Format(time.RFC3339Nano),
		}
		if payment {
			data.LastPaid = &row
		} else {
			data.Recent = append(data.Recent, row)
		}
	}
	if err := rows.Err(); err != nil {
		return workspaceActivity{}, err
	}
	if err := rows.Close(); err != nil {
		return workspaceActivity{}, err
	}
	if err := tx.Commit(); err != nil {
		return workspaceActivity{}, err
	}
	current, err := overviewReportProjects(ctx, s.db, s.config.Username, "")
	if err != nil {
		return workspaceActivity{}, err
	}
	if !slices.EqualFunc(projects, current, sameOverviewProject) {
		return workspaceActivity{}, errReportEvidence
	}
	return data, nil
}

func (s *Service) workspaceOverviewActivity(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	merchantReportAdmission(c, func(c *gin.Context) {
		ctx := c.Request.Context()
		data, err := s.readWorkspaceActivity(ctx)
		if err != nil || ctx.Err() != nil {
			unavailable(c)
			return
		}
		if s.workspaceAccess(c) {
			success(c, 200, data)
		}
	})
}
