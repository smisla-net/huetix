package owner

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/smisla-net/huetix/backend/gateway/linkv2"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
)

// A private settlement identity is required by all existing reservation and
// scanner foreign keys. It has no merchant credentials or directory entry.
// Different offers to the same recipient share its permanent watch.
func (s *Service) directOwner() string { return "huetix:direct:" + s.config.Username }

var directRails = map[string]string{
	"usdt.bep20": "bsc", "bsc.bnb": "bsc", "usdc.bep20": "bsc", "usdt.ton": "ton", "ton.gram": "ton",
	"usdt.erc20": "ethereum", "usdc.erc20": "ethereum", "ethereum.eth": "ethereum", "tron.trx": "tron", "usdt.trc20": "tron",
	"bitcoin.btc": "bitcoin", "litecoin.ltc": "litecoin",
}
var directUSD = regexp.MustCompile(`^(0|[1-9][0-9]{0,28})\.[0-9]{2}$`)
var directRequest = regexp.MustCompile(`^[a-f0-9]{32}$`)
var directRef = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)

type offerInfo struct {
	Merchant  string `json:"merchant"`
	Reference string `json:"reference"`
	Purpose   string `json:"purpose"`
	Support   string `json:"support"`
	Minutes   int    `json:"minutes"`
}
type directRequestData struct {
	linkv2.Request
	offerInfo
	ID        string            `json:"request_id"`
	Amount    string            `json:"amount"`
	Addresses map[string]string `json:"addresses"`
}

func (s *Service) directLinks(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	ctx := c.Request.Context()
	rows, err := s.db.QueryContext(ctx, `SELECT l.id,l.details->>'reference',l.details->>'merchant',coalesce(l.selected_amount,l.fixed_amount,''),l.expires_at,
 coalesce(CASE WHEN o.status='waiting' AND o.expires_at<=now() THEN 'expired' ELSE o.status END,CASE WHEN b.trade_id IS NOT NULL THEN 'paid' WHEN i.expires_at<=now() THEN 'expired' WHEN i.trade_id IS NOT NULL THEN 'issued' WHEN l.selected_method IS NOT NULL THEN 'issued' WHEN l.expires_at<=now() THEN 'expired' ELSE 'open' END)
 FROM huetix_m0.paylinks l LEFT JOIN huetix_m0.orders o ON o.trade_id=l.trade_id
 LEFT JOIN huetix_utxo.invoices i ON i.trade_id=l.trade_id LEFT JOIN huetix_utxo.callback_outbox b ON b.trade_id=i.trade_id
 WHERE l.owner_username=$1 AND l.routes<>'{}'::jsonb ORDER BY l.expires_at DESC LIMIT 100`, s.directOwner())
	if err != nil {
		unavailable(c)
		return
	}
	defer rows.Close()
	list := []gin.H{}
	for rows.Next() {
		var id, ref, name, price, state string
		var expiry any
		if rows.Scan(&id, &ref, &name, &price, &expiry, &state) != nil {
			unavailable(c)
			return
		}
		list = append(list, gin.H{"url": s.config.CheckoutOrigin + "/pay/link/" + id, "reference": ref, "merchant": name, "amount": price, "status": state, "expires": expiry})
	}
	if rows.Err() != nil {
		unavailable(c)
		return
	}
	methods := []string{}
	for m := range directRails {
		methods = append(methods, m)
	}
	sort.Strings(methods)
	if filter := s.config.Sources.OfferMethods; filter != nil {
		methods, err = filter(ctx, methods)
		if err != nil {
			unavailable(c)
			return
		}
	}
	success(c, 200, gin.H{"checkout": s.config.CheckoutOrigin, "methods": methods, "items": list})
}

func (s *Service) directLink(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	if s.config.InvoiceOnlyCheckout {
		unavailable(c)
		return
	}
	var d directRequestData
	if !s.config.EnablePayments || !decodeBounded(c, &d, 8192) || !directRequest.MatchString(d.ID) || !displayText(d.Merchant, 64) || !directRef.MatchString(d.Reference) ||
		d.Purpose != "" && !displayText(d.Purpose, 160) || d.Support != "" && !validDestination(d.Support) || d.Minutes < 1 || d.Minutes > 9999 ||
		len(d.Addresses) == 0 || len(d.Addresses) > 12 || d.Amount != "" && (!directUSD.MatchString(d.Amount) || d.Amount == "0.00") {
		invalid(c)
		return
	}
	ctx := c.Request.Context()
	methods := []string{}
	for m, a := range d.Addresses {
		if directRails[m] == "" || !displayText(a, 128) {
			invalid(c)
			return
		}
		methods = append(methods, m)
	}
	sort.Strings(methods)
	meta, _ := json.Marshal(struct {
		offerInfo
		Format string `json:"format,omitempty"`
	}{d.offerInfo, d.Format})
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	principal := s.directOwner()
	routes := map[string]string{}
	// Always lock scopes in stable order. Reject attempts to move a watch
	// between ordinary projects or to modify an existing recipient.
	type recipient struct {
		network, address string
		methods          []string
	}
	targets := map[string]*recipient{}
	var ids []string
	for _, m := range methods {
		n, a := directRails[m], d.Addresses[m]
		family := n
		if n == "bsc" || n == "ethereum" {
			family = "evm"
			if n == "ethereum" {
				if _, _, err := ethrail.Recipient(a); err != nil {
					invalid(c)
					return
				}
			}
			a = strings.ToLower(a)
		}
		if n == "ton" {
			_, friendly, ok := normalizeTONAddress(a)
			if !ok {
				invalid(c)
				return
			}
			a = friendly
		}
		sum := sha256.Sum256([]byte(principal + "\x00" + family + "\x00" + a))
		id := "prj_" + hex.EncodeToString(sum[:16])
		key := id + "/" + n
		if targets[key] == nil {
			targets[key] = &recipient{network: n, address: a}
			ids = append(ids, key)
		}
		targets[key].methods = append(targets[key].methods, m)
		routes[m] = id
	}
	sort.Strings(ids)
	mapping, _ := json.Marshal(routes)
	var saved string
	lookup := func() error {
		var same bool
		err := tx.QueryRowContext(ctx, `SELECT id,methods=$3 AND coalesce(fixed_amount,'')=$4 AND details=$5::jsonb AND routes=$6::jsonb
 FROM huetix_m0.paylinks WHERE owner_username=$1 AND request_id=$2 AND routes<>'{}'::jsonb`, principal, d.ID, strings.Join(methods, ","), d.Amount, string(meta), string(mapping)).Scan(&saved, &same)
		if err == nil && !same {
			return errors.New("changed request")
		}
		return err
	}
	if err := lookup(); errors.Is(err, sql.ErrNoRows) {
		for _, id := range ids {
			r := targets[id]
			id, _, _ = strings.Cut(id, "/")
			if err := s.registerDirect(ctx, tx, id, r.network, r.address, r.methods); err != nil {
				failure(c, 409, "recipient_unavailable")
				return
			}
		}
		token, err := randomID("", 32)
		if err != nil {
			unavailable(c)
			return
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.paylinks(id,project_id,owner_username,request_id,methods,fixed_amount,expires_at,routes,details)
 VALUES($1,$2,$3,$4,$5,nullif($6,''),clock_timestamp()+$7::int*interval '1 minute',$8::jsonb,$9::jsonb) ON CONFLICT DO NOTHING`,
			token, routes[methods[0]], principal, d.ID, strings.Join(methods, ","), d.Amount, d.Minutes, string(mapping), string(meta))
		if err != nil {
			unavailable(c)
			return
		}
		if lookup() != nil {
			failure(c, 409, "payment_conflict")
			return
		}
	} else if err != nil {
		failure(c, 409, "payment_conflict")
		return
	}
	if err := linkv2.Attach(ctx, tx, saved, "", s.config.CheckoutOrigin, d.Request, s.VerifyLinkQuote); err != nil {
		if errors.Is(err, linkv2.ErrTerms) {
			failure(c, 409, "link.terms_changed")
		} else {
			unavailable(c)
		}
		return
	}
	if s.commitSetupWrite(c, tx) {
		if s.config.WorkspaceBSC != nil {
			s.config.WorkspaceBSC.Notify()
		}
		success(c, 200, gin.H{"checkout_url": s.config.CheckoutOrigin + "/pay/link/" + saved})
	}
}

// The existing signed outbox sends its terminal notification only to this
// installation. This endpoint never decides payment status or credits funds.
func (s *Service) directReceipt(c *gin.Context) {
	host, ok := originHost(s.config.CheckoutOrigin)
	if !ok || c.Request.Host != host || !projectPattern.MatchString(c.Param("id")) {
		c.Status(404)
		return
	}
	c.Status(http.StatusOK)
}

func (s *Service) registerDirect(ctx context.Context, tx *sql.Tx, id, n, a string, methods []string) error {
	bad := errors.New("unavailable settlement scope")
	_, err := tx.ExecContext(ctx, `INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,$2,'Huetix Direct') ON CONFLICT DO NOTHING`, id, s.directOwner())
	if err != nil {
		return err
	}
	var configured bool
	if tx.QueryRowContext(ctx, `SELECT callback_version IS NOT NULL FROM huetix_m0.projects WHERE id=$1 AND owner_username=$2 FOR UPDATE`, id, s.directOwner()).Scan(&configured) != nil {
		return bad
	}
	if !configured {
		key, err := randomID("", 32)
		if err != nil {
			return err
		}
		dest := s.config.CheckoutOrigin + "/api/portal/direct/" + id
		if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES($1,1,$2,$3)`, id, dest, key); err != nil {
			return err
		}
		if n == "ton" || (n == "bsc" || n == "ethereum") && s.config.USDCCatalog {
			// Callback history is immutable. Configure the correct profiles before
			// publishing the current version.
			if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,ton_profile,bsc_usdc_profile)
 VALUES($1,2,$2,$3,CASE WHEN $4='ton' THEN 'epusdt-ton-memo-v1' END,CASE WHEN $4 IN ('bsc','ethereum') THEN $5 END)`, id, dest, key, n, usdcstore.CallbackProfile); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `UPDATE huetix_m0.projects SET callback_version=(SELECT max(version) FROM huetix_m0.callback_versions WHERE project_id=$1) WHERE id=$1`, id); err != nil {
			return err
		}
	}
	switch n {
	case "bsc":
		address, ok := normalizeAddress(a)
		if !ok || address == usdcstore.Contract {
			return bad
		}
		var current string
		if tx.QueryRowContext(ctx, `SELECT coalesce(current_address,'') FROM huetix_m0.projects WHERE id=$1`, id).Scan(&current) != nil || current != "" && current != address {
			return bad
		}
		if current == "" {
			if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.recipients(address,project_id) VALUES($1,$2)`, address, id); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE huetix_m0.projects SET current_address=$2 WHERE id=$1`, id, address); err != nil {
				return err
			}
		}
		for _, m := range methods {
			if m == "usdt.bep20" {
				continue
			}
			if s.config.WorkspaceBSC == nil {
				return bad
			}
			var rev int64
			var usdc, bnb bool
			if tx.QueryRowContext(ctx, `SELECT b.revision,coalesce(m.usdc_version=p.callback_version,false),coalesce(m.bnb_enabled,false) FROM huetix_coss.bsc b CROSS JOIN huetix_m0.projects p LEFT JOIN huetix_coss.bsc_methods m ON m.project_id=p.id WHERE p.id=$1 AND b.singleton`, id).Scan(&rev, &usdc, &bnb) != nil {
				return bad
			}
			if m == "usdc.bep20" && !usdc {
				err = s.config.WorkspaceBSC.SetUSDC(ctx, tx, id, true, rev)
			}
			if m == "bsc.bnb" && !bnb {
				on := true
				err = s.config.WorkspaceBSC.Save(ctx, tx, id, bscsettings.Change{Revision: &rev, BNB: &on})
			}
			if err != nil {
				return err
			}
		}
	case "ethereum":
		if s.config.Ethereum == nil || s.config.Ethereum.Set == nil {
			return bad
		}
		return s.config.Ethereum.Set(ctx, tx, id, a, true)
	case "tron":
		if s.config.TRON == nil || s.config.TRON.Set == nil {
			return bad
		}
		if !configured {
			return s.config.TRON.Set(ctx, tx, id, a, true)
		}
	case "ton":
		if !s.config.TONCatalog || s.tonAddressClose != nil {
			return bad
		}
		if !configured {
			raw, friendly, ok := normalizeTONAddress(a)
			if !ok {
				return bad
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.ton_owners(owner_raw,project_id,friendly) VALUES($1,$2,$3)`, raw, id, friendly); err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `UPDATE huetix_m0.projects SET current_ton_owner_raw=$2 WHERE id=$1`, id, raw)
		}
	case "bitcoin", "litecoin":
		rail := s.config.Bitcoin
		if n == "litecoin" {
			rail = s.config.Litecoin
		}
		if rail == nil || !rail.Automatic() {
			return bad
		}
		if !configured {
			v, e := rail.Settings(ctx, tx, id)
			if e != nil {
				return e
			}
			on := true
			_, err = rail.SaveSettings(ctx, tx, id, utxo.AutomaticChange{Address: a, CallbackVersion: &v.CallbackVersion, Enabled: &on, Minimum: v.Minimum, Maximum: v.Maximum, Depth: v.Depth, Revision: &v.Revision})
		}
	default:
		return bad
	}
	return err
}
