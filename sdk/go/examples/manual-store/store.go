// Package store connects the MANUAL fiat v2 client and paid-v3 verifier
// to a merchant-owned PostgreSQL ledger. It never accesses Huetix SQL.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"

	merchant "github.com/smisla-net/huetix/sdk/go"
)

// Schema is for one-time installation by the merchant database owner.
//
//go:embed schema.sql
var Schema string

var (
	ErrUnavailable = errors.New("store order unavailable or inconsistent")
	ErrUnknown     = errors.New("creation unconfirmed: reconcile the same shop order by read")
	projectID      = regexp.MustCompile("^prj_[0-9a-f]{32}$")
	versionID      = regexp.MustCompile("^[1-9][0-9]{0,18}$")
	orderID        = regexp.MustCompile("^[A-Za-z0-9_-]{1,96}$")
	amount         = regexp.MustCompile(`^(0|[1-9][0-9]{0,28})(\.[0-9]{2,3})?$`)
)

// Rule is an independently confirmed issuance interval [From,To) in Unix milliseconds.
type Rule struct {
	ProjectID, Origin, Fiat, CallbackURL, KeyVersion string
	From, To                                         int64
}

type Config struct {
	ProjectID, Origin, CallbackURL, CurrentVersion string
	SigningKeys                                    map[string][]byte
	Rules                                          []Rule
}

type Store struct {
	db       *sql.DB
	cfg      Config
	endpoint *url.URL
}

func (Config) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "store.Config(redacted)") }
func (Store) Format(s fmt.State, _ rune)  { _, _ = io.WriteString(s, "store.Store(redacted)") }

// New binds a fixed, trusted route and project, independent of buyer and webhook data.
func New(db *sql.DB, c Config) (*Store, error) {
	u, err := url.Parse(c.CallbackURL)
	if err != nil || db == nil || !projectID.MatchString(c.ProjectID) || !versionID.MatchString(c.CurrentVersion) ||
		u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path == "" || u.RawPath != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || c.CallbackURL != "https://"+u.Host+u.Path ||
		len(c.SigningKeys[c.CurrentVersion]) == 0 {
		return nil, ErrUnavailable
	}
	keys := make(map[string][]byte)
	for v, k := range c.SigningKeys {
		if !versionID.MatchString(v) || len(k) == 0 {
			return nil, ErrUnavailable
		}
		keys[v] = append([]byte(nil), k...)
	}
	c.SigningKeys = keys
	c.Rules = append([]Rule(nil), c.Rules...)
	for _, r := range c.Rules {
		if r.From >= r.To {
			return nil, ErrUnavailable
		}
	}
	return &Store{db, c, u}, nil
}

// Issuance timestamps on the wire have second precision. Even partial
// overlaps are ambiguous, including a key rotation within that second.
func (c Config) version(fiat string, at time.Time) (string, error) {
	start := at.Truncate(time.Second).UnixMilli()
	end := start + 1000
	var found string
	for _, r := range c.Rules {
		if r.ProjectID != c.ProjectID || r.Origin != c.Origin || r.Fiat != fiat || r.From >= end || start >= r.To {
			continue
		}
		if found != "" || r.From > start || r.To < end || r.CallbackURL != c.CallbackURL || len(c.SigningKeys[r.KeyVersion]) == 0 {
			return "", ErrUnavailable
		}
		found = r.KeyVersion
	}
	if found == "" {
		return "", ErrUnavailable
	}
	return found, nil
}

type Intent struct{ ShopOrder, Fiat, Money string }

func (i Intent) valid() bool {
	if !orderID.MatchString(i.ShopOrder) || !amount.MatchString(i.Money) || strings.Trim(i.Money, "0.") == "" {
		return false
	}
	_, frac, _ := strings.Cut(i.Money, ".")
	for _, f := range merchant.ManualFiatCurrencyFormats() {
		if i.Fiat == f.Currency {
			return len(frac) == f.Scale
		}
	}
	return false
}

type Result struct {
	TradeID, PaymentURL string
	Status              merchant.ManualFiatStatus
	Credited            bool
}

// Claim an immutable reference before contacting Create. Only the INSERT
// winner can POST. A crash between commit and POST requires reconciliation.
func (s *Store) claim(ctx context.Context, i Intent) (string, bool, error) {
	c := s.cfg
	var ref string
	err := s.db.QueryRowContext(ctx, `SELECT ref FROM store_orders WHERE project=$1 AND shop_order=$2
 AND origin=$3 AND endpoint=$4 AND fiat=$5 AND money=$6`, c.ProjectID, i.ShopOrder, c.Origin, c.CallbackURL, i.Fiat, i.Money).Scan(&ref)
	if err == nil {
		return ref, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, ErrUnavailable
	}
	v, err := c.version(i.Fiat, time.Now())
	if err != nil || v != c.CurrentVersion {
		return "", false, ErrUnavailable
	}
	var random [20]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", false, ErrUnavailable
	}
	ref = "shop-" + hex.EncodeToString(random[:])
	// A concurrent winner makes this call fail closed. Its next read will
	// either find that binding or reject different immutable terms.
	var claimed string
	err = s.db.QueryRowContext(ctx, `INSERT INTO store_orders(project,shop_order,origin,endpoint,ref,fiat,money)
 VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING ref`, c.ProjectID, i.ShopOrder, c.Origin, c.CallbackURL, ref, i.Fiat, i.Money).Scan(&claimed)
	if err != nil || claimed != ref {
		return "", false, ErrUnavailable
	}
	return ref, true, nil
}

// Checkout accepts only authenticated, server-side intent. Repeat the same
// call after any uncertain result. Never generate a replacement shop ID.
func (s *Store) Checkout(ctx context.Context, token string, i Intent) (Result, error) {
	if !i.valid() {
		return Result{}, ErrUnavailable
	}
	c := s.cfg
	client, err := merchant.NewClient(c.Origin, token)
	if err != nil || client.ConfirmProject(ctx, c.ProjectID) != nil {
		return Result{}, ErrUnavailable
	}
	api, err := merchant.NewManualFiatClient(c.Origin, token)
	if err != nil {
		return Result{}, ErrUnavailable
	}
	ref, first, err := s.claim(ctx, i)
	if err != nil {
		return Result{}, err
	}
	var o merchant.ManualFiatOrder
	if first {
		o, err = api.CreateOrder(ctx, merchant.ManualFiatCreateInput{ExternalOrderID: ref, Fiat: i.Fiat, Money: i.Money})
		if err != nil || o.Created == nil || !*o.Created {
			return Result{}, ErrUnknown
		}
	} else {
		o, err = api.GetOrder(ctx, ref)
		if err != nil || o.Created != nil {
			return Result{}, ErrUnavailable
		}
	}
	if o.ExternalOrderID != ref || o.Original.Currency != i.Fiat || o.Original.Decimal != i.Money {
		return Result{}, ErrUnavailable
	}
	return s.bind(ctx, i, o, first)
}

func immutable(o merchant.ManualFiatOrder) merchant.ManualFiatOrder {
	o.Created = nil
	o.Status = ""
	return o
}

func (s *Store) bind(ctx context.Context, i Intent, o merchant.ManualFiatOrder, first bool) (Result, error) {
	c := s.cfg
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Result{}, ErrUnavailable
	}
	defer tx.Rollback()
	var saved []byte
	var version, trade sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT saved,version,trade FROM store_orders
 WHERE project=$1 AND shop_order=$2 AND ref=$3 AND origin=$4 AND endpoint=$5 AND fiat=$6 AND money=$7 FOR UPDATE`,
		c.ProjectID, i.ShopOrder, o.ExternalOrderID, c.Origin, c.CallbackURL, i.Fiat, i.Money).Scan(&saved, &version, &trade)
	if err != nil {
		return Result{}, ErrUnavailable
	}
	if !trade.Valid {
		at, err := time.Parse(time.RFC3339, o.CreatedAtUTC)
		if err != nil {
			return Result{}, ErrUnavailable
		}
		v, err := c.version(i.Fiat, at)
		if err != nil || first && v != c.CurrentVersion {
			return Result{}, ErrUnavailable
		}
		raw, err := json.Marshal(o)
		if err != nil {
			return Result{}, ErrUnavailable
		}
		var bound string
		err = tx.QueryRowContext(ctx, `UPDATE store_orders SET trade=$1,version=$2,saved=$3
  WHERE project=$4 AND shop_order=$5 AND trade IS NULL RETURNING trade`, o.TradeID, v, raw, c.ProjectID, i.ShopOrder).Scan(&bound)
		if err != nil || bound != o.TradeID {
			return Result{}, ErrUnavailable
		}
	} else {
		var prev merchant.ManualFiatOrder
		if trade.String != o.TradeID || len(c.SigningKeys[version.String]) == 0 || first && version.String != c.CurrentVersion ||
			json.Unmarshal(saved, &prev) != nil || immutable(prev) != immutable(o) {
			return Result{}, ErrUnavailable
		}
	}
	var credited bool
	err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM store_credits WHERE project=$1 AND trade=$2)", c.ProjectID, o.TradeID).Scan(&credited)
	if err != nil || tx.Commit() != nil {
		return Result{}, ErrUnavailable
	}
	result := Result{TradeID: o.TradeID, Status: o.Status, Credited: credited}
	expiry, err := time.Parse(time.RFC3339, o.ExpiredAtUTC)
	if err == nil && !credited && o.Status == merchant.ManualFiatWaiting && expiry.After(time.Now()) {
		result.PaymentURL = o.PaymentURL
	}
	return result, nil
}

// Credited reads the merchant ledger without an API token or network request.
func (s *Store) Credited(ctx context.Context, id string) (bool, error) {
	var paid bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM store_credits c WHERE c.project=o.project AND c.trade=o.trade)
 FROM store_orders o WHERE project=$1 AND shop_order=$2 AND origin=$3 AND endpoint=$4`, s.cfg.ProjectID, id, s.cfg.Origin, s.cfg.CallbackURL).Scan(&paid)
	if err != nil {
		return false, ErrUnavailable
	}
	return paid, nil
}
