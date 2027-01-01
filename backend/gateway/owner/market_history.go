package owner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"time"
)

// Market history is display-only. Never use these samples for issuance,
// matching or settlement. No project or invoice identifier leaves Postgres.
func RunMarketHistory(ctx context.Context, db *sql.DB, market func(context.Context) map[string]MarketRate) {
	timer := time.NewTicker(90 * time.Second)
	defer timer.Stop()
	var lastFailure time.Time
	for {
		if err := sampleMarket(ctx, db, market); err != nil && ctx.Err() == nil && time.Since(lastFailure) > 15*time.Minute {
			slog.Warn("Historical market sample unavailable", "operation", err.Error())
			lastFailure = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}

func sampleMarket(parent context.Context, db *sql.DB, market func(context.Context) map[string]MarketRate) error {
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	var active bool
	// Avoid polling providers for idle installations or USDT-only orders.
	check, stop := context.WithTimeout(ctx, time.Second)
	err := db.QueryRowContext(check, `SELECT EXISTS(
 SELECT FROM huetix_m0.orders WHERE status='waiting' AND expires_at>now() AND method NOT LIKE 'usdt.%'
 UNION ALL SELECT FROM huetix_utxo.invoices i JOIN huetix_utxo.cursor c USING(network)
 WHERE i.network IN ('bitcoin:main','litecoin:main') AND (c.height<i.last_eligible_height OR EXISTS (
 SELECT FROM huetix_utxo.observations obs WHERE obs.trade_id=i.trade_id AND obs.height>i.after_height AND obs.height<=i.last_eligible_height))
 AND NOT EXISTS (SELECT FROM huetix_utxo.callback_outbox b WHERE b.trade_id=i.trade_id AND b.project_id=i.project_id))`).Scan(&active)
	stop()
	if err != nil {
		return errors.New("activity check")
	}
	if !active {
		return nil
	}
	if err := saveMarketSample(ctx, db, market(ctx), time.Now().UTC()); err != nil {
		return errors.New("capture or persistence")
	}
	return nil
}

// One immutable observation per 90-second bucket, including the USDT
// denominator. Missing or stale quotes remain absent. Concurrent samplers
// cannot overwrite the quote shown for a past payment.
func saveMarketSample(ctx context.Context, db *sql.DB, market map[string]MarketRate, now time.Time) error {
	sample := map[string]MarketRate{}
	for method := range workspaceQuoteProviders {
		q, ok := market[method]
		if !ok || q.Observed.After(now) || !freshWorkspaceQuote(q, now) || len(q.Source) > 160 {
			continue
		}
		price, ok := rateDecimal(q.Rate)
		if ok && price.Sign() > 0 {
			sample[method] = q
		}
	}
	if _, ok := sample["usdt.bep20"]; !ok || len(sample) < 2 {
		return errors.New("incomplete market")
	}
	payload, err := json.Marshal(sample)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO huetix_coss.preferences(scope,section,revision,settings)
 VALUES ('market-history-v1',floor(extract(epoch FROM statement_timestamp())/90)::bigint::text,1,$1::jsonb)
 ON CONFLICT(scope,section) DO NOTHING`, string(payload))
	return err
}

// Never cast provider data to a PostgreSQL timestamp. Ignore malformed rows,
// including an invalid newest row, without making the order itself unreadable.
func withHistoricalMarket(raw json.RawMessage) json.RawMessage {
	var fact map[string]json.RawMessage
	if json.Unmarshal(raw, &fact) != nil || fact == nil {
		return raw
	}
	var at time.Time
	var candidates []json.RawMessage
	_ = json.Unmarshal(fact["valuation_at"], &at)
	_ = json.Unmarshal(fact["market_candidates"], &candidates)
	delete(fact, "market_candidates")
	fact["historical_market"] = json.RawMessage("null")
	valid := func(q MarketRate) bool {
		price, ok := rateDecimal(q.Rate)
		return ok && price.Sign() > 0 && len(q.Source) <= 160 && freshWorkspaceQuote(q, at) && !q.Observed.After(at)
	}
	for _, candidate := range candidates {
		var pair struct {
			Asset MarketRate `json:"asset"`
			USDT  MarketRate `json:"usdt"`
		}
		if !at.IsZero() && json.Unmarshal(candidate, &pair) == nil && valid(pair.Asset) && valid(pair.USDT) {
			encoded, err := json.Marshal(pair)
			if err == nil {
				fact["historical_market"] = encoded
				break
			}
		}
	}
	result, err := json.Marshal(fact)
	if err != nil {
		return raw
	}
	return result
}
