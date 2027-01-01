package linkv2

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const Format = "huetix-paylink-v2"

// The link, route and original price are committed together. The runtime
// receives no UPDATE or DELETE grant on these choices, even after settlement.
const Schema = `
CREATE TABLE huetix_coss.link_contracts (
 link_id text PRIMARY KEY REFERENCES huetix_m0.paylinks(id),
 external_id text NOT NULL UNIQUE CHECK (external_id ~ '^paylink2:[a-f0-9]{32}$'),
 request_hash bytea NOT NULL CHECK (octet_length(request_hash)=32),
 quote jsonb, mode text NOT NULL CHECK(mode IN ('inherit','custom','none')),
 destination text NOT NULL, signing_key text NOT NULL, key_version text NOT NULL
);
GRANT SELECT,INSERT ON huetix_coss.link_contracts TO huetix_runtime;
`

var ErrTerms = errors.New("invalid or changed payment link terms")
var externalPattern = regexp.MustCompile(`^paylink2:[a-f0-9]{32}$`)
var dnsPart = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

type Request struct {
	Format      string `json:"format,omitempty"`
	Mode        string `json:"hook,omitempty"`
	Destination string `json:"hook_url,omitempty"`
	SigningKey  string `json:"hook_key,omitempty"`
	Ticket      string `json:"ticket,omitempty"`
}
type Verifier func(project, ticket string) (Quote, error)
type Terms struct {
	Quote                                                Quote
	Destination, KeyVersion, SigningKey, Mode, Reference string
}

func (Request) String() string   { return "<payment link request>" }
func (Request) GoString() string { return "<payment link request>" }
func (Terms) String() string     { return "<payment link terms>" }
func (Terms) GoString() string   { return "<payment link terms>" }

// The public URL cannot be used to predict or pre-claim an invoice ID
// through the ordinary Merchant API. Retries use the same private binding.
func ExternalID(ctx context.Context, db *sql.DB, id string) (string, error) {
	var external string
	err := db.QueryRowContext(ctx, `SELECT external_id FROM huetix_coss.link_contracts WHERE link_id=$1`, id).Scan(&external)
	if err != nil || !externalPattern.MatchString(external) {
		return "", ErrTerms
	}
	return external, nil
}

// This validates syntax at configuration time. The HTTPS delivery transport
// independently verifies every DNS answer, pins the dial and forbids redirects.
func customDestination(raw string) bool {
	if len(raw) > 512 || strings.ContainsAny(raw, "?#\\") || strings.TrimSpace(raw) != raw {
		return false
	}
	u, e := url.ParseRequestURI(raw)
	if e != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Host != u.Hostname() || len(u.Host) > 253 || net.ParseIP(u.Host) != nil {
		return false
	}
	parts := strings.Split(u.Host, ".")
	if len(parts) < 2 || slices.Contains([]string{"test", "invalid", "local", "localhost", "internal"}, parts[len(parts)-1]) {
		return false
	}
	for _, p := range parts {
		if !dnsPart.MatchString(p) {
			return false
		}
	}
	return true
}

func usdQuote(usd string) Quote {
	minor := strings.TrimLeft(strings.ReplaceAll(usd, ".", ""), "0")
	return Quote{Currency: "USD", Amount: usd, Minor: minor, Scale: 2, Rate: "1", USDPrice: "1", USD: usd, Source: "identity"}
}

// Attach runs in the same owner-authorized transaction as paylinks INSERT.
// A retry verifies the original private inputs without consulting today's
// exchange rate, callback configuration or a now-expired quote.
func Attach(ctx context.Context, tx *sql.Tx, id, project, checkoutOrigin string, req Request, verify Verifier) error {
	if req == (Request{}) {
		return nil
	}
	if req.Format != Format {
		return ErrTerms
	}
	encoded, err := json.Marshal(req)
	if err != nil {
		return ErrTerms
	}
	digest := sha256.Sum256(encoded)
	var stored []byte
	err = tx.QueryRowContext(ctx, `SELECT request_hash FROM huetix_coss.link_contracts WHERE link_id=$1`, id).Scan(&stored)
	if err == nil {
		if subtle.ConstantTimeCompare(digest[:], stored) != 1 {
			return ErrTerms
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var methods, usd, anchor string
	err = tx.QueryRowContext(ctx, `SELECT methods,coalesce(fixed_amount,''),project_id FROM huetix_m0.paylinks
 WHERE id=$1 AND details->>'format'=$2 AND (($3='' AND routes<>'{}'::jsonb) OR (project_id=$3 AND routes='{}'::jsonb))
 AND selected_method IS NULL FOR UPDATE`, id, Format, project).Scan(&methods, &usd, &anchor)
	if err != nil {
		return err
	}
	var raw any
	if usd != "" {
		q := usdQuote(usd)
		if req.Ticket != "" {
			if verify == nil {
				return ErrTerms
			}
			q, err = verify(project, req.Ticket)
			if err != nil || q.Currency == "USD" || q.USD != usd || !slices.Contains(strings.Split(methods, ","), q.Published().Method) {
				return ErrTerms
			}
		}
		if q.Validate() != nil {
			return ErrTerms
		}
		b, err := json.Marshal(q)
		if err != nil {
			return err
		}
		raw = string(b)
	} else if req.Ticket != "" {
		return ErrTerms
	}
	var opaque [16]byte
	if _, err := rand.Read(opaque[:]); err != nil {
		return err
	}
	external := "paylink2:" + hex.EncodeToString(opaque[:])
	destination, key, version := req.Destination, req.SigningKey, external
	switch req.Mode {
	case "custom":
		if !customDestination(destination) || len(key) < 32 || len(key) > 128 || strings.IndexFunc(key, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
			return ErrTerms
		}
	case "inherit", "local":
		if project == "" || destination != "" || key != "" {
			return ErrTerms
		}
		var n int64
		err = tx.QueryRowContext(ctx, `SELECT v.destination,v.signing_key,v.version FROM huetix_m0.projects p
    JOIN huetix_m0.callback_versions v ON (p.id,p.callback_version)=(v.project_id,v.version)
    WHERE p.id=$1 FOR UPDATE OF p`, project).Scan(&destination, &key, &n)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTerms
		}
		if err != nil {
			return err
		}
		if req.Mode == "local" {
			// Keep the requested consent in the retry hash. Persist an inherited
			// route only if the locked project still uses its local receipt.
			var local bool
			err = tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT FROM huetix_coss.demo_local_projects d
 JOIN huetix_m0.callback_versions initial ON (initial.project_id,initial.version)=(d.project_id,d.initial_version)
 WHERE d.project_id=$1 AND (initial.destination,initial.signing_key)=($2,$3))`, project, destination, key).Scan(&local)
			if err != nil {
				return err
			}
			if !local {
				return ErrTerms
			}
			req.Mode = "inherit"
		}
		version = strconv.FormatInt(n, 10)
	case "none":
		if destination != "" || key != "" || checkoutOrigin == "" {
			return ErrTerms
		}
		var private [32]byte
		if _, err := rand.Read(private[:]); err != nil {
			return err
		}
		key = hex.EncodeToString(private[:])
		destination = checkoutOrigin + "/api/portal/direct/" + anchor
	default:
		return ErrTerms
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO huetix_coss.link_contracts(link_id,external_id,request_hash,quote,mode,destination,signing_key,key_version)
 VALUES($1,$2,$3,$4::jsonb,$5,$6,$7,$8)`, id, external, digest[:], raw, req.Mode, destination, key, version)
	return err
}

// ForSettlement never uses the current project callback. The exact issuer
// transaction persisted the method, USD price and route even if writing the
// public checkout projection was interrupted before trade_id was copied back.
func ForSettlement(ctx context.Context, tx *sql.Tx, project, trade, external, method, usd string) (Terms, bool, error) {
	var t Terms
	if !externalPattern.MatchString(external) {
		return t, false, nil
	}
	if tx == nil {
		return t, false, ErrTerms
	}
	// Previously installed non-Workspace profiles have no v2 table. An ordinary
	// merchant may have chosen an ID with the same prefix in those profiles.
	var installed bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('huetix_coss.link_contracts') IS NOT NULL`).Scan(&installed); err != nil {
		return Terms{}, false, err
	}
	if !installed {
		return Terms{}, false, nil
	}
	var raw []byte
	var valid bool
	table := "huetix_m0.orders"
	if method == "bitcoin.btc" || method == "litecoin.ltc" {
		table = "huetix_utxo.invoices"
	}
	err := tx.QueryRowContext(ctx, `SELECT c.mode,c.destination,c.signing_key,c.key_version,c.quote,coalesce(l.details->>'reference',''),
 coalesce((l.details->>'format'=$6 AND coalesce(l.routes->>l.selected_method,l.project_id)=$2
 AND l.selected_method=$3 AND l.selected_amount::numeric=$4::numeric
 AND ((l.fixed_amount IS NULL AND c.quote IS NULL) OR (l.fixed_amount=l.selected_amount AND c.quote->>'usd'=l.fixed_amount)) AND (l.trade_id IS NULL OR l.trade_id=$5)
 AND EXISTS(SELECT FROM `+table+` o WHERE o.trade_id=$5 AND o.project_id=$2 AND o.external_order_id=$1 AND o.price_usd=$4::numeric)),false)
 FROM huetix_coss.link_contracts c JOIN huetix_m0.paylinks l ON l.id=c.link_id WHERE c.external_id=$1 AND (l.project_id=$2 OR EXISTS(SELECT FROM jsonb_each_text(l.routes) r WHERE r.value=$2))`,
		external, project, method, usd, trade, Format).Scan(&t.Mode, &t.Destination, &t.SigningKey, &t.KeyVersion, &raw, &t.Reference, &valid)
	if errors.Is(err, sql.ErrNoRows) {
		return Terms{}, false, nil
	}
	if err != nil {
		return Terms{}, false, err
	}
	if !valid || t.Destination == "" || t.SigningKey == "" {
		return Terms{}, false, ErrTerms
	}
	if len(raw) == 0 {
		whole, frac, _ := strings.Cut(usd, ".")
		t.Quote = usdQuote(whole + "." + (frac + "00")[:2])
	} else if json.Unmarshal(raw, &t.Quote) != nil {
		return Terms{}, false, ErrTerms
	}
	if t.Quote.Validate() != nil {
		return Terms{}, false, ErrTerms
	}
	if t.Reference == "" {
		t.Reference = external
	}
	return t, true, nil
}

// PublicQuote returns the buyer's price projection.
func PublicQuote(ctx context.Context, db *sql.DB, id, format string, fixed sql.NullString) (*Quote, error) {
	quote, err := StoredQuote(ctx, db, id, format, fixed)
	if err != nil || quote == nil {
		return nil, err
	}
	published := quote.Published()
	return &published, nil
}

// StoredQuote reads the immutable price and internal allocation limit for redemption.
func StoredQuote(ctx context.Context, db *sql.DB, id, format string, fixed sql.NullString) (*Quote, error) {
	if format != Format {
		return nil, ErrTerms
	}
	var raw []byte
	if err := db.QueryRowContext(ctx, `SELECT quote FROM huetix_coss.link_contracts WHERE link_id=$1`, id).Scan(&raw); err != nil {
		return nil, err
	}
	if !fixed.Valid && len(raw) == 0 {
		return nil, nil
	}
	var q Quote
	if !fixed.Valid || json.Unmarshal(raw, &q) != nil || q.USD != fixed.String || q.Validate() != nil {
		return nil, ErrTerms
	}
	return &q, nil
}
