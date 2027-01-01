//go:build linux

package epusdtreceiver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	merchanttest "github.com/smisla-net/huetix/backend/testutil/merchant"
)

const ethereumProfile = "epusdt-ethereum-v1"
const ethCreditTable = "public.isolated_ethereum_credit_v1"
const ethCreditDDL = "CREATE TABLE " + ethCreditTable + ` (
  site text NOT NULL, trade_id text NOT NULL, external_id text NOT NULL,
  event_id text NOT NULL UNIQUE, method text NOT NULL, credited_raw text NOT NULL,
  body_sha256 bytea NOT NULL CHECK(octet_length(body_sha256)=32),
  PRIMARY KEY(site,trade_id), UNIQUE(site,external_id))`

// InstallIsolatedEthereumMerchant is only for an explicitly marked, private,
// disposable test merchant database, never the gateway or an existing shop.
func InstallIsolatedEthereumMerchant(ctx context.Context, db *sql.DB) error {
	return installEthMerchant(ctx, db, nil)
}

func installEthMerchant(ctx context.Context, db *sql.DB, grant func(*sql.Tx) error) error {
	if db == nil {
		return errInstallFixed
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var safe bool
	err = tx.QueryRowContext(ctx, `SELECT inet_server_addr() IS NULL AND current_setting('listen_addresses')=''
	AND shobj_description(oid,'pg_database')='huetix-test:ethereum-receiver' AND NOT EXISTS(
	SELECT FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='public' AND c.relkind IN ('r','p','v','m','f')) FROM pg_database WHERE datname=current_database()`).Scan(&safe)
	if err != nil || !safe {
		return errInstallFixed
	}
	if _, err = tx.ExecContext(ctx, ethCreditDDL); err != nil {
		return err
	}
	if grant != nil {
		if err := grant(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type ethCredit struct{ site, trade, external, recipient, method, raw, id string }

func ethPayload(raw []byte, site FixedSite, recipient string) (ethCredit, int) {
	f, ok := parseReceiverFrontFields(raw, 20)
	if !ok {
		return ethCredit{}, http.StatusBadRequest
	}
	o, sign, ok := decodeEthFields(f)
	if !ok {
		return ethCredit{}, http.StatusBadRequest
	}
	if !fixedSiteValid(site) || site.ID != o.site || !strings.EqualFold(recipient, o.recipient) || !merchanttest.VerifyFlatSignature(sign, site.SigningMaterial, sign["signature"]) {
		return ethCredit{}, http.StatusForbidden
	}
	return o, http.StatusOK
}
func decodeEthFields(f map[string]json.RawMessage) (ethCredit, map[string]any, bool) {
	var o ethCredit
	bad := func() (ethCredit, map[string]any, bool) { return ethCredit{}, nil, false }
	// Every key and JSON scalar type is checked before EPUSDT canonicalization.
	// In particular a native null contract is not an empty string or a missing key.
	sign := make(map[string]any, len(f))
	valid := true
	txt := func(k string) string {
		var s string
		if !tronScalarEncodings(f[k]) || json.Unmarshal(f[k], &s) != nil {
			valid = false
			return ""
		}
		sign[k] = s
		return s
	}
	for _, k := range []string{"chain_id", "status", "decimals", "amount"} {
		if f[k] == nil {
			return bad()
		}
		sign[k] = json.Number(string(f[k]))
	}
	o = ethCredit{site: txt("project_id"), trade: txt("trade_id"), external: txt("order_id"), recipient: txt("token"), method: txt("trade_type"), raw: txt("actual_amount_raw"), id: txt("event_id")}
	amt, tx, alias, kind, crypto, network, sig := txt("actual_amount"), txt("tx_hash"), txt("block_transaction_id"), txt("event_kind"), txt("crypto"), txt("network"), txt("signature")
	if string(f["chain_id"]) != "1" || string(f["status"]) != "2" || network != "ethereum-mainnet" || !stagingReceiverTrade.MatchString(o.trade) || o.external == "" || len(o.external) > 128 || strings.TrimSpace(o.external) != o.external || strings.IndexFunc(o.external, unicode.IsControl) >= 0 || !receiverBNBSignature.MatchString(sig) {
		return bad()
	}
	if _, ok := fixedTransactionHash(tx); !ok || alias != tx {
		return bad()
	}
	if usd, ok := tonExactDecimal(string(f["amount"]), 2); !ok || usd != string(f["amount"]) {
		return bad()
	}
	const usdt = "0xdac17f958d2ee523a2206206994597c13d831ec7"
	const usdc = "0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48"
	addr := strings.ToLower(o.recipient)
	if !receiverBNBAddress.MatchString(addr) || !strings.HasPrefix(o.recipient, "0x") || strings.HasPrefix(addr, "0x"+strings.Repeat("0", 36)) || addr == usdt || addr == usdc {
		return bad()
	}
	scale := 6
	wantID := "ethereum-mainnet:" + tx + ":" + kind
	switch o.method {
	case "usdt.erc20", "usdc.erc20":
		contract, index := txt("token_contract"), txt("event_index")
		if kind != "erc20_log" || o.method == "usdt.erc20" && (crypto != "USDT" || contract != usdt) || o.method == "usdc.erc20" && (crypto != "USDC" || contract != usdc) {
			return bad()
		}
		if !receiverTRONIndex.MatchString(index) {
			return bad()
		}
		if _, err := strconv.ParseUint(index, 10, 31); err != nil {
			return bad()
		}
		wantID += ":" + index
	case "ethereum.eth":
		if crypto != "ETH" || kind != "native_transfer" || string(f["token_contract"]) != "null" || f["event_index"] != nil {
			return bad()
		}
		sign["token_contract"] = nil
		scale = 18
	default:
		return bad()
	}
	if !valid || len(sign) != len(f) || o.id != wantID || string(f["decimals"]) != strconv.Itoa(scale) || !receiverTRONRaw.MatchString(o.raw) {
		return bad()
	}
	if _, ok := tonExactDecimal(amt, scale); !ok {
		return bad()
	}
	n, _ := new(big.Int).SetString(o.raw, 10)
	r, _ := new(big.Rat).SetString(amt)
	den := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(scale)), nil)
	if n.BitLen() > 256 || r.Cmp(new(big.Rat).SetFrac(n, den)) != 0 {
		return bad()
	}
	return o, sign, true
}

// EthereumMerchantHandler is an isolated, project-qualified merchant that credits
// signed gateway receipts. There is no manual per-invoice registration. Existing
// real merchants can use their own order record and ordinary signed endpoint.
func EthereumMerchantHandler(db *sql.DB, site FixedSite, recipient string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.ContentLength < 1 || r.ContentLength > receiverFrontLimit || len(r.TransferEncoding) != 0 || len(r.Header.Values("Content-Encoding")) != 0 || len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		payload, err := io.ReadAll(io.LimitReader(r.Body, receiverFrontLimit+1))
		if err != nil || int64(len(payload)) != r.ContentLength {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		o, status := ethPayload(payload, site, recipient)
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		if db == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		tx, err := db.BeginTx(r.Context(), nil)
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		defer tx.Rollback()
		d := sha256.Sum256(payload)
		_, err = tx.ExecContext(r.Context(), "INSERT INTO "+ethCreditTable+"(site,trade_id,external_id,event_id,method,credited_raw,body_sha256) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING", o.site, o.trade, o.external, o.id, o.method, o.raw, d[:])
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var old []byte
		err = tx.QueryRowContext(r.Context(), "SELECT body_sha256 FROM ONLY "+ethCreditTable+" WHERE site=$1 AND trade_id=$2", o.site, o.trade).Scan(&old)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !bytes.Equal(old, d[:]) {
			w.WriteHeader(http.StatusConflict)
			return
		}
		if err != nil || tx.Commit() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}
