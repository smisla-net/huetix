package owner

import (
	"context"
	_ "embed"
	"encoding/json"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

//go:embed workspace_index.sql
var workspaceIndex string

const catalogProjects = `
SELECT json_build_object('projects',coalesce(json_agg(summary),'[]')) FROM (
 SELECT p.id project,
   stats.total,stats.paid,stats.waiting,stats.expired,stats.cancelled,stats.paid_usd,
   json_build_object(
     'accent',CASE WHEN brand.settings->>'accent' IN ('blue','green','purple','orange') THEN brand.settings->>'accent' ELSE '' END,
     'logo',CASE WHEN length(brand.settings->>'logo')<=131072 AND
       length(brand.settings->>'logo')%4=0 AND brand.settings->>'logo' ~ '^/9j/[A-Za-z0-9+/]*={0,2}$'
       THEN brand.settings->>'logo' ELSE '' END) brand,
   (SELECT count(*) FROM huetix_coss.conversations t WHERE t.project_id=p.id AND EXISTS(
     SELECT FROM huetix_coss.messages m WHERE m.conversation=t.id AND m.buyer AND NOT m.seen)) unread,
   ARRAY(SELECT method FROM (VALUES
    ('usdt.bep20',p.current_address IS NOT NULL),('usdc.bep20',p.current_address IS NOT NULL AND bm.usdc_version=p.callback_version),
    ('bsc.bnb',p.current_address IS NOT NULL AND bm.bnb_enabled),
    ('ton.gram',p.current_ton_owner_raw IS NOT NULL),('usdt.ton',p.current_ton_owner_raw IS NOT NULL),
    ('tron.trx',p.current_tron_recipient IS NOT NULL),('usdt.trc20',p.current_tron_recipient IS NOT NULL),
    ('ethereum.eth',p.current_eth_recipient IS NOT NULL),('usdt.erc20',p.current_eth_recipient IS NOT NULL),
    ('usdc.erc20',p.current_eth_recipient IS NOT NULL)) x(method,configured) WHERE configured
    UNION SELECT CASE network WHEN 'bitcoin:main' THEN 'bitcoin.btc' ELSE 'litecoin.ltc' END FROM huetix_utxo.receivers
     WHERE project_id=p.id AND network IN ('bitcoin:main','litecoin:main') ORDER BY 1) methods,
   ARRAY(SELECT row_to_json(r) FROM (SELECT * FROM invoices WHERE project=p.id ORDER BY at DESC,trade DESC LIMIT 4) r) recent,
   ARRAY(SELECT row_to_json(r) FROM (
    SELECT to_char(at AT TIME ZONE 'UTC','YYYY-MM-DD') AS day,method,count(*) payments,
      trim_scale(sum(amount::numeric))::text paid_amount,sum(money::numeric)::text paid_usd FROM invoices
    WHERE project=p.id AND state='paid' GROUP BY 1,2 ORDER BY 1,2) r) days
 FROM projects p LEFT JOIN huetix_coss.bsc_methods bm ON bm.project_id=p.id
 LEFT JOIN huetix_coss.preferences brand ON brand.scope=p.id AND brand.section='profile'
 CROSS JOIN LATERAL (SELECT count(*) total,count(*) FILTER (WHERE state='paid') paid,
   count(*) FILTER (WHERE state='waiting') waiting,count(*) FILTER (WHERE state='expired') expired,
   count(*) FILTER (WHERE state='cancelled') cancelled,coalesce(sum(money::numeric) FILTER (WHERE state='paid'),0)::text paid_usd
   FROM invoices WHERE project=p.id) stats
) summary`

const catalogOrders = `
WITH filtered AS (
 SELECT * FROM invoices WHERE ($5='' OR strpos(lower(trade),lower($5))>0 OR strpos(lower(external),lower($5))>0)
 -- Anchor in the scoped invoice set, before applying mutable delivery filters.
 AND ($11::text='' OR CASE WHEN $10 THEN (at,trade) > (SELECT at,trade FROM invoices WHERE trade=$11)
                           ELSE (at,trade) < (SELECT at,trade FROM invoices WHERE trade=$11) END)
 AND ($6::text[] IS NULL OR method=ANY($6)) AND ($7='' OR state=$7)
 AND ($8='' OR (NOT merchant_hook AND $8='not_started') OR (merchant_hook AND (delivery=$8 OR ($8='unconfirmed' AND delivery IN ('pending','retry','unavailable')))))
)
SELECT json_build_object('total',(SELECT count(*) FROM filtered),
 'counts',CASE WHEN $12::boolean THEN (
  SELECT json_build_object('total',count(*),'paid',count(*) FILTER (WHERE state='paid'),
   'waiting',count(*) FILTER (WHERE state='waiting'),'expired',count(*) FILTER (WHERE state='expired'),
   'cancelled',count(*) FILTER (WHERE state='cancelled')) FROM filtered) END,'orders',ARRAY(
 SELECT row_to_json(r) FROM (
  SELECT f.*,(SELECT count(*) FROM huetix_coss.conversations t WHERE t.project_id=f.project AND t.trade=f.trade AND EXISTS(
    SELECT FROM huetix_coss.messages m WHERE m.conversation=t.id AND m.buyer AND NOT m.seen)) unread
  FROM filtered f ORDER BY CASE WHEN $10 THEN at END, CASE WHEN $10 THEN trade END,at DESC,trade DESC LIMIT 6 OFFSET $9
 ) r))`

var indexReads = make(chan struct{}, 2)

type indexWindow struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func (w indexWindow) bounds() (time.Time, time.Time, bool) {
	if w.From == "" && w.To == "" {
		return time.Unix(0, 0), time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC), true
	}
	a, errA := time.Parse(time.DateOnly, w.From)
	b, errB := time.Parse(time.DateOnly, w.To)
	return a, b.AddDate(0, 0, 1), errA == nil && errB == nil && !b.Before(a) && b.Sub(a) <= 366*24*time.Hour
}

func (s *Service) projectIndex(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	var r struct {
		indexWindow
		Projects []string `json:"projects"`
	}
	if !decodeBounded(c, &r, 8192) || len(r.Projects) == 0 || len(r.Projects) > 96 {
		invalid(c)
		return
	}
	s.readIndex(c, catalogProjects, r.indexWindow, r.Projects)
}
func (s *Service) orderIndex(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	var r struct {
		indexWindow
		Project       string   `json:"project"`
		Query         string   `json:"query"`
		Methods       []string `json:"methods"`
		State         string   `json:"state"`
		Delivery      string   `json:"delivery"`
		Oldest        bool     `json:"oldest"`
		Offset        int      `json:"offset"`
		AfterTrade    string   `json:"after_trade"`
		IncludeCounts bool     `json:"include_counts"`
	}
	if !decodeBounded(c, &r, 2048) || len(r.Query) > 256 || len(r.Methods) > 12 || r.Offset < 0 ||
		(r.AfterTrade != "" && (r.Project == "" || r.Offset != 0 || !reportTradeID.MatchString(r.AfterTrade))) ||
		!oneOf(r.State, "", "paid", "expired", "cancelled", "waiting") ||
		!oneOf(r.Delivery, "", "acknowledged", "not_started", "unconfirmed", "retry", "pending", "unavailable") {
		invalid(c)
		return
	}
	var projects []string
	if r.Project != "" {
		projects = []string{r.Project}
	}
	s.readIndex(c, catalogOrders, r.indexWindow, projects, r.Query, r.Methods, r.State, r.Delivery, r.Offset, r.Oldest, r.AfterTrade, r.IncludeCounts)
}
func (s *Service) readIndex(c *gin.Context, suffix string, window indexWindow, projects []string, params ...any) {
	from, to, ok := window.bounds()
	if !ok {
		invalid(c)
		return
	}
	// Order search and the project catalogue can overlap with read-only
	// reports, but their database work is bounded independently.
	ctx, cancel := context.WithTimeout(c.Request.Context(), merchantReportBudget)
	defer cancel()
	select {
	case indexReads <- struct{}{}:
		defer func() { <-indexReads }()
	case <-ctx.Done():
		unavailable(c)
		return
	}
	var response json.RawMessage
	var before, after string
	args := append([]any{s.config.Username, projects, from, to}, params...)
	// The scoped project snapshot covers counts as well as the visible page.
	// Reauthorize outside this statement before exposing either to the caller.
	// Older ordinary databases do not have a demo registry. The built-in
	// empty relation also suffices for review writes that only read order state.
	var local bool
	if err := s.db.QueryRowContext(ctx, `SELECT to_regclass('huetix_coss.demo_local_projects') IS NOT NULL`).Scan(&local); err != nil {
		unavailable(c)
		return
	}
	indexSQL := workspaceIndex
	if local {
		indexSQL = strings.Replace(indexSQL, "/*demo_registry*/", "UNION ALL SELECT project_id,initial_version FROM huetix_coss.demo_local_projects", 1)
	}
	query := indexSQL + `, result(data) AS (` + suffix + `)
	SELECT data, (SELECT coalesce(jsonb_object_agg(id,name),'{}')::text FROM projects) FROM result`
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&response, &before); err != nil {
		unavailable(c)
		return
	}
	if err := s.db.QueryRowContext(ctx, `SELECT coalesce(jsonb_object_agg(id,name),'{}')::text FROM huetix_m0.projects
		WHERE owner_username=$1 AND ($2::text[] IS NULL OR id=ANY($2))`, args[:2]...).Scan(&after); err != nil || before != after {
		unavailable(c)
		return
	}
	if len(params) == 1 && strings.Contains(suffix, "'market_candidates'") {
		response = withHistoricalMarket(response)
	}
	if s.workspaceAccess(c) {
		success(c, 200, response)
	}
}

// Day totals group saved invoice prices by their own denomination. They are
// neither current exchange estimates nor book entries for transfers.
// Only the optional Telegram capture profile stores the timestamp of the
// conventional payment event. Never infer it from the callback or block.
const capturedConfirmation = `    (SELECT min(n.occurred_at) FROM huetix_notify.project_intents n
     WHERE n.project_id=f.project AND n.method=o.method AND n.event_kind='payment.confirmed'
       AND n.event_ref='EV-'||left(encode(sha256(convert_to(json_build_array('huetix.event.v1',f.project,f.trade,'payment.confirmed')::text,'UTF8')),'hex'),32)
       AND n.order_ref='HX-'||left(encode(sha256(convert_to(json_build_array('huetix.order.v1',f.project,f.trade)::text,'UTF8')),'hex'),32)
       AND n.amount_raw=o.payable_raw AND n.occurred_at>=o.created_at HAVING min(n.occurred_at)=max(n.occurred_at))`

// BookedTimeInstalledSQL includes the delegated ETH evidence installed on the
// complete workspace schema. Scope projects and order alias o to the reader.
func BookedTimeInstalledSQL() string {
	return strings.Replace(bookedTimeSQL(), "-- OPTIONAL_DELEGATED_EVIDENCE", merchantReportDelegated, 1)
}

func bookedTimeSQL() string {
	const start = "    LEFT JOIN LATERAL (\n"
	const end = "    ) evidence ON true"
	_, tail, ok := strings.Cut(merchantReportSQL, start)
	evidence, _, complete := strings.Cut(tail, end)
	if !ok || !complete {
		return "NULL::timestamptz"
	}
	return `(SELECT to_timestamp(min(evidence.included_epoch)::double precision)
 FROM projects p JOIN huetix_m0.payment_effects e ON (e.project_id,e.trade_id)=(p.id,o.trade_id)
 CROSS JOIN LATERAL (` + evidence + `
 ) evidence
 WHERE p.id=o.project_id AND evidence.raw=o.payable_raw
 AND evidence.included_epoch>=extract(epoch FROM o.created_at)
 AND evidence.included_epoch<extract(epoch FROM o.expires_at)
 HAVING count(*)=1)`
}

func invoiceFacts(withCapture bool) string {
	confirmedAt := "NULL::timestamptz"
	if withCapture {
		confirmedAt = capturedConfirmation
	}
	return `
WITH prices AS (
 SELECT currency,original::numeric amount,state FROM invoices
 UNION ALL
 SELECT fixed_fiat_terms_v1#>>'{original_money,currency}',(fixed_fiat_terms_v1#>>'{original_money,decimal}')::numeric,status
 FROM projects p JOIN huetix_m0.orders o ON o.project_id=p.id
 WHERE o.price_usd IS NULL AND o.fixed_fiat_terms_v1 IS NOT NULL AND o.created_at>=$3 AND o.created_at<$4
)
SELECT json_build_object('trade',f.trade,'state',f.state,'at',f.at,'currency',f.currency,'original',f.original,'merchant_hook',f.merchant_hook,
  'historical_destination',CASE WHEN f.merchant_hook THEN (
    SELECT saved.destination FROM projects p
    JOIN huetix_m0.callback_versions saved ON (saved.project_id,saved.version)=(p.id,coalesce(o.callback_version,
      (SELECT u.callback_version FROM huetix_utxo.invoices u
       WHERE (u.project_id,u.trade_id,u.method)=(f.project,f.trade,f.method))))
    LEFT JOIN huetix_m0.callback_versions active ON (active.project_id,active.version)=(p.id,p.callback_version)
    WHERE p.id=f.project AND f.external NOT LIKE 'paylink2:%'
      AND saved.destination IS DISTINCT FROM active.destination
      AND saved.destination ~ '^https://[a-zA-Z0-9.-]+(/[^?#[:space:]]*)?$'
    UNION ALL
    SELECT c.destination FROM huetix_coss.link_contracts c JOIN huetix_m0.paylinks l ON l.id=c.link_id
    JOIN projects p ON p.id=f.project
    LEFT JOIN huetix_m0.callback_versions active ON (active.project_id,active.version)=(p.id,p.callback_version)
    WHERE c.external_id=f.external AND c.mode IN ('custom','inherit') AND l.owner_username=$1
      AND l.details->>'format'='huetix-paylink-v2' AND l.trade_id=f.trade AND l.selected_method=f.method
      AND coalesce(l.routes->>l.selected_method,l.project_id)=f.project
      AND c.destination IS DISTINCT FROM active.destination
      AND c.destination ~ '^https://[a-zA-Z0-9.-]+(/[^?#[:space:]]*)?$'
  ) END,
  'review',(SELECT settings FROM huetix_coss.preferences WHERE scope=f.project AND section='order-review:'||f.trade),
  'adjustment',CASE WHEN o.method='usdt.bep20' AND o.amount_policy='m0-usdt-cent-allocation-v1'
      AND o.adjustment_usdt>0 THEN trim_scale(o.adjustment_usdt)::text END,
  'included',CASE WHEN f.state='paid' AND o.method IN ('usdt.bep20','usdc.bep20') THEN (
    SELECT to_timestamp(i.block_time) FROM huetix_m0.payment_effects e
    JOIN huetix_m0.inbox i USING(chain_id,tx_hash,ordinal)
    JOIN huetix_m0.settlement_results s USING(chain_id,tx_hash,ordinal)
    WHERE (e.project_id,e.trade_id)=(f.project,f.trade) AND s.disposition='booked'
      AND (s.paid_event_id,s.project_id,s.trade_id)=(e.event_id,f.project,f.trade)
      AND i.contract=o.token_contract AND i.raw_amount=o.payable_raw AND NOT i.incident
      AND i.block_time>=extract(epoch FROM o.created_at) AND i.block_time<extract(epoch FROM o.expires_at)
  ) END,
  'credited',confirmation.at,
  'valuation_at',valuation.at,
  'market_candidates',(SELECT json_agg(json_build_object('asset',h.settings->f.method,'usdt',h.settings->'usdt.bep20') ORDER BY h.changed_at DESC)
    FROM generate_series(0,4) AS lag(n)
    JOIN huetix_coss.preferences h ON h.scope='market-history-v1'
     AND h.section=(floor(extract(epoch FROM valuation.at)/90)::bigint-lag.n)::text
    WHERE valuation.at IS NOT NULL AND h.changed_at<=valuation.at
      AND h.changed_at>=valuation.at-interval '5 minutes'
      AND h.settings ? f.method AND h.settings ? 'usdt.bep20'
      AND pg_column_size(h.settings)<32768),
  'delivery',f.delivery,'attempts',f.attempts,'acknowledged',f.acknowledged,'checked',statement_timestamp(),
  'totals',ARRAY(SELECT row_to_json(r) FROM (
    SELECT currency AS unit,count(*) AS count,sum(amount)::text issued,
    count(*) FILTER (WHERE state='paid') payments,coalesce(sum(amount) FILTER (WHERE state='paid'),0)::text paid
    FROM prices GROUP BY currency ORDER BY currency) r),
  'threads',ARRAY(SELECT json_build_object('id',t.id,'closed',t.closed,
    'waiting',NOT t.closed AND (SELECT m.buyer FROM huetix_coss.messages m WHERE m.conversation=t.id ORDER BY m.id DESC LIMIT 1),
    'unread',EXISTS(SELECT FROM huetix_coss.messages m WHERE m.conversation=t.id AND m.buyer AND NOT m.seen))
    FROM huetix_coss.conversations t WHERE t.trade=f.trade AND t.project_id=f.project ORDER BY t.touched DESC))
FROM invoices f LEFT JOIN huetix_m0.orders o ON (o.project_id,o.trade_id,o.method)=(f.project,f.trade,f.method)
CROSS JOIN LATERAL (SELECT CASE WHEN f.state='paid' THEN coalesce(
    (SELECT b.paid_at FROM huetix_utxo.callback_outbox b
      WHERE (b.project_id,b.trade_id)=(f.project,f.trade) AND f.method IN ('bitcoin.btc','litecoin.ltc')),
    ` + confirmedAt + `
    ) END AS at) confirmation
CROSS JOIN LATERAL (SELECT CASE WHEN f.state='paid' THEN
 CASE WHEN f.method IN ('bitcoin.btc','litecoin.ltc') THEN
  (SELECT obs.block_time FROM huetix_utxo.callback_outbox settled
   JOIN huetix_utxo.observations obs USING(network,txid,vout,trade_id)
   JOIN huetix_utxo.invoices i ON (i.project_id,i.trade_id)=(settled.project_id,settled.trade_id)
   WHERE (settled.project_id,settled.trade_id)=(f.project,f.trade)
    AND i.method=f.method AND obs.height>i.after_height AND obs.height<=i.last_eligible_height
    AND obs.block_time<=settled.paid_at)
 ELSE ` + bookedTimeSQL() + ` END END AS at) valuation
WHERE f.trade=$5`
}

func (s *Service) orderFacts(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	var r struct {
		Trade string `json:"trade"`
		Day   string `json:"day"`
	}
	if !decodeBounded(c, &r, 256) || !contactTrade.MatchString(r.Trade) || r.Day == "" {
		invalid(c)
		return
	}
	s.readIndex(c, invoiceFacts(s.config.Telegram != nil && s.config.Telegram.DeliveryRead != nil), indexWindow{From: r.Day, To: r.Day}, []string{c.Param("project_id")}, r.Trade)
}
