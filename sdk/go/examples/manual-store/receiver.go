package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"time"

	merchant "github.com/smisla-net/huetix/sdk/go"
)

var tradeID = regexp.MustCompile("^[A-Za-z0-9]{18}$")

// ServeHTTP is a direct TLS endpoint. Do not acknowledge a delivery on
// lookup failure, unconfirmed commit, or any non-identical replay.
func (s *Store) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.TLS == nil || r.Host != s.endpoint.Host ||
		r.URL.RequestURI() != s.endpoint.Path || len(r.Header.Values("Content-Type")) != 1 ||
		r.Header.Get("Content-Type") != "application/json" || len(r.Header.Values("Content-Encoding")) != 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16*1024))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if s.accept(ctx, raw) != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// Use the unsigned trade only to find the locally bound order. The SDK
// authenticates the unchanged bytes before any credit or replay decision.
func hint(raw []byte) string {
	var envelope struct{ Payload string }
	var payload struct {
		Trade string `json:"trade_id"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return ""
	}
	data, err := base64.RawURLEncoding.DecodeString(envelope.Payload)
	if err != nil || json.Unmarshal(data, &payload) != nil || !tradeID.MatchString(payload.Trade) {
		return ""
	}
	return payload.Trade
}

func (s *Store) accept(ctx context.Context, raw []byte) error {
	trade := hint(raw)
	if trade == "" {
		return ErrUnavailable
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ErrUnavailable
	}
	defer tx.Rollback()
	c := s.cfg
	var ref, fiat, money, version string
	var saved []byte
	err = tx.QueryRowContext(ctx, `SELECT ref,fiat,money,version,saved FROM store_orders
 WHERE project=$1 AND trade=$2 AND origin=$3 AND endpoint=$4 FOR UPDATE`, c.ProjectID, trade, c.Origin, c.CallbackURL).
		Scan(&ref, &fiat, &money, &version, &saved)
	var order merchant.ManualFiatOrder
	if err != nil || json.Unmarshal(saved, &order) != nil || order.ExternalOrderID != ref || order.TradeID != trade ||
		order.Original.Currency != fiat || order.Original.Decimal != money {
		return ErrUnavailable
	}
	e, err := merchant.VerifyManualPaidV3(raw, merchant.ManualPaidV3Binding{
		ProjectID: c.ProjectID, KeyVersion: version, SigningKey: c.SigningKeys[version], Saved: order,
	})
	if err != nil {
		return ErrUnavailable
	}

	args := []any{c.ProjectID, trade, ref, version, fiat, e.Original.MinorUnits, e.EventID, e.WireSHA256}
	_, err = tx.ExecContext(ctx, `INSERT INTO store_credits(project,trade,ref,version,fiat,minor,event,wire_sha256)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT (project,trade) DO NOTHING`, args...)
	if err != nil {
		return ErrUnavailable
	}
	var same bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM store_credits WHERE project=$1 AND trade=$2
 AND ref=$3 AND version=$4 AND fiat=$5 AND minor=$6 AND event=$7 AND wire_sha256=$8)`, args...).Scan(&same)
	if err != nil || !same || tx.Commit() != nil {
		return ErrUnavailable
	}
	return nil
}
