package gateway

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

const (
	bscKrakenURL    = "https://api.kraken.com/0/public/Trades?pair=USDTUSD&count=1"
	bscKrakenPair   = "USDTZUSD"
	bscKrakenSource = "kraken-spot-usdt-usd-bsc-reference-v1"
)

func parseBSCKraken(body []byte, observed time.Time) (orderstore.Quote, error) {
	// The public recent-trades response is deliberately restricted to one
	// trade in the fixed legacy pair, independent of pagination coordinates.
	if len(body) > 4<<10 {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	envelope, ok := bscQuoteObject(body)
	var failures []json.RawMessage
	if !ok || len(envelope) != 2 || json.Unmarshal(envelope["error"], &failures) != nil ||
		failures == nil || len(failures) != 0 {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	result, ok := bscQuoteObject(envelope["result"])
	var rows, trade []json.RawMessage
	if !ok || len(result) != 2 || !krakenPositiveID(bscQuoteText(result["last"])) ||
		json.Unmarshal(result[bscKrakenPair], &rows) != nil || len(rows) != 1 ||
		json.Unmarshal(rows[0], &trade) != nil || len(trade) != 7 || !krakenPositiveID(string(trade[6])) {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	// Require a positive executed volume and the ancillary wire types.
	// Side, order type and flags do not change the USD reference.
	if !bscQuotePositiveDecimal(bscQuoteText(trade[1])) ||
		bscQuoteText(trade[3]) == "" || bscQuoteText(trade[4]) == "" ||
		len(trade[5]) == 0 || trade[5][0] != '"' {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	at, ok := krakenTradeUTC(string(trade[2]))
	if !ok {
		return orderstore.Quote{}, errBSCQuoteEvidence
	}
	return bscQuoteAt(bscQuoteText(trade[0]), bscKrakenSource, at, observed)
}

func krakenPositiveID(raw string) bool {
	if raw == "" || len(raw) > 20 || raw[0] < '1' || raw[0] > '9' {
		return false
	}
	_, err := strconv.ParseUint(raw, 10, 64)
	return err == nil
}

// Recent Trades returns Unix seconds as a JSON number. Read its original
// numeric spelling: float64 would change timestamps at freshness boundaries.
func krakenTradeUTC(raw string) (time.Time, bool) {
	seconds, fraction, _ := strings.Cut(raw, ".")
	if len(seconds) > 10 || len(fraction) > 9 || !bscQuotePositiveDecimal(raw) {
		return time.Time{}, false
	}
	sec, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil || sec <= 0 {
		return time.Time{}, false
	}
	nsec, err := strconv.ParseInt(fraction+strings.Repeat("0", 9-len(fraction)), 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(sec, nsec).UTC(), true
}
