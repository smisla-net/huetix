package owner

import (
	"github.com/smisla-net/huetix/backend/paymentcontract"

	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/usdcstore"
	"github.com/shopspring/decimal"
)

// These tables contain no customer data or sample rows on an ordinary install.
// A guest grant is committed only in the transaction that creates its invoice.
const demoSchema = `
CREATE TABLE huetix_coss.demo_local_projects(
 project_id text PRIMARY KEY, initial_version bigint NOT NULL DEFAULT 1 CHECK(initial_version=1),
 FOREIGN KEY(project_id,initial_version) REFERENCES huetix_m0.callback_versions(project_id,version));
GRANT SELECT,INSERT ON huetix_coss.demo_local_projects TO huetix_runtime;
CREATE TABLE huetix_coss.demo_policy(
 singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),
 revision bigint NOT NULL CHECK(revision>0), enabled boolean NOT NULL,
 project_id text NOT NULL REFERENCES huetix_m0.projects(id),
 methods jsonb NOT NULL CHECK(jsonb_typeof(methods)='array'));
CREATE TABLE huetix_coss.demo_sessions(
 digest text PRIMARY KEY, peer text NOT NULL, expires_at timestamptz NOT NULL);
CREATE INDEX demo_sessions_expiry ON huetix_coss.demo_sessions(expires_at);
CREATE INDEX demo_sessions_peer ON huetix_coss.demo_sessions(peer);
CREATE TABLE huetix_coss.demo_orders(
 external_id text PRIMARY KEY, project_id text NOT NULL REFERENCES huetix_m0.projects(id),
 guest text NOT NULL, peer text NOT NULL, request_id text NOT NULL, method text NOT NULL,
 amount_usd numeric NOT NULL CHECK(amount_usd>0), address text NOT NULL, recipient text NOT NULL,
 callback_version bigint NOT NULL, created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(guest,request_id), FOREIGN KEY(project_id,callback_version) REFERENCES huetix_m0.callback_versions(project_id,version));
CREATE INDEX demo_orders_time ON huetix_coss.demo_orders(created_at);
GRANT SELECT,INSERT,UPDATE ON huetix_coss.demo_policy TO huetix_runtime;
GRANT SELECT,INSERT,DELETE,UPDATE(expires_at) ON huetix_coss.demo_sessions TO huetix_runtime;
GRANT SELECT,INSERT ON huetix_coss.demo_orders TO huetix_runtime;
`

// Keep the standard invoice and signed outbox contracts. The destination is
// an internal routing identifier only. There is no HTTP endpoint at this path.
func (s *Service) initLocalProject(ctx context.Context, tx *sql.Tx, id string) error {
	key, err := randomID("", 32)
	if err != nil {
		return err
	}
	dest := s.config.CheckoutOrigin + paymentcontract.LocalCallbackPath(id)
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key,ton_profile,bsc_usdc_profile)
 VALUES ($1,1,$2,$3,'epusdt-ton-memo-v1',$4)`, id, dest, key, usdcstore.CallbackProfile); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_coss.demo_local_projects(project_id) VALUES ($1)`, id); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE huetix_m0.projects SET callback_version=1 WHERE id=$1`, id)
	return err
}

type DemoOption struct {
	Method   string `json:"method"`
	Address  string `json:"address"`
	Callback string `json:"callback"`
	Version  int64  `json:"version"`
}
type DemoMethod struct {
	DemoOption
	MinUSD string `json:"min_usd"`
	MaxUSD string `json:"max_usd"`
}
type DemoPolicy struct {
	Revision int64        `json:"revision"`
	Project  string       `json:"project"`
	Enabled  bool         `json:"enabled"`
	Methods  []DemoMethod `json:"methods"`
}
type DemoProject struct {
	ID      string       `json:"id"`
	Name    string       `json:"name"`
	Options []DemoOption `json:"options"`
}

// The same read model is used to present the owner's consent, filter guest
// methods, and re-check the frozen recipient under the issuer's project lock.
const demoOptions = `
SELECT p.id,p.name,coalesce(x.method,''),coalesce(x.address,''),coalesce(x.destination,''),coalesce(x.version,0)
FROM huetix_m0.projects p
LEFT JOIN huetix_m0.ton_owners t ON (t.project_id,t.owner_raw)=(p.id,p.current_ton_owner_raw)
LEFT JOIN huetix_m0.tron_recipients r ON (r.project_id,r.recipient_hex)=(p.id,p.current_tron_recipient)
LEFT JOIN huetix_m0.eth_recipients e ON (e.project_id,e.recipient_hex)=(p.id,p.current_eth_recipient)
LEFT JOIN huetix_coss.bsc_methods b ON b.project_id=p.id
LEFT JOIN LATERAL (
 SELECT m.method,m.address,c.destination,c.version FROM (
 VALUES
 ('usdt.bep20',p.current_address,p.callback_version),
 ('usdc.bep20',p.current_address,CASE WHEN b.usdc_version=p.callback_version THEN b.usdc_version END),
 ('bsc.bnb',p.current_address,CASE WHEN b.bnb_enabled AND b.bnb_address=p.current_address AND b.bnb_version=p.callback_version THEN b.bnb_version END),
 ('ton.gram',t.friendly,p.callback_version),('usdt.ton',t.friendly,p.callback_version),
 ('usdt.trc20',r.recipient_base58,p.tron_callback_version),('tron.trx',r.recipient_base58,p.tron_callback_version),
 ('usdt.erc20',e.recipient_display,p.eth_callback_version),('usdc.erc20',e.recipient_display,p.eth_callback_version),
 ('ethereum.eth',e.recipient_display,p.eth_callback_version)
 UNION ALL SELECT CASE a.network WHEN 'bitcoin:main' THEN 'bitcoin.btc' ELSE 'litecoin.ltc' END,a.address,p.callback_version
 FROM huetix_utxo.receivers a WHERE a.project_id=p.id AND a.network IN ('bitcoin:main','litecoin:main')
 ) m(method,address,version)
 JOIN huetix_m0.callback_versions c ON (c.project_id,c.version)=(p.id,m.version)
 JOIN huetix_m0.callback_versions live ON (live.project_id,live.version)=(p.id,p.callback_version)
 WHERE m.address IS NOT NULL AND c.destination=live.destination AND c.signing_key=live.signing_key
) x ON true
WHERE p.owner_username=$1 AND ($2='' OR p.id=$2)
ORDER BY p.id,x.method`

func demoProjects(ctx context.Context, tx *sql.Tx, username, project string) ([]DemoProject, error) {
	rows, err := tx.QueryContext(ctx, demoOptions, username, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	projects := []DemoProject{}
	for rows.Next() {
		var id, name string
		var o DemoOption
		if err = rows.Scan(&id, &name, &o.Method, &o.Address, &o.Callback, &o.Version); err != nil {
			return nil, err
		}
		if len(projects) == 0 || projects[len(projects)-1].ID != id {
			projects = append(projects, DemoProject{ID: id, Name: name, Options: []DemoOption{}})
		}
		last := &projects[len(projects)-1]
		if o.Method != "" {
			last.Options = append(last.Options, o)
		}
	}
	return projects, rows.Err()
}

func demoPolicy(ctx context.Context, tx *sql.Tx, lock bool) (DemoPolicy, error) {
	var p DemoPolicy
	p.Methods = []DemoMethod{}
	q := `SELECT revision,enabled,project_id,methods FROM huetix_coss.demo_policy WHERE singleton`
	if lock {
		q += " FOR UPDATE"
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, q).Scan(&p.Revision, &p.Enabled, &p.Project, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	err = json.Unmarshal(raw, &p.Methods)
	return p, err
}

var demoMoney = regexp.MustCompile(`^(0|[1-9][0-9]{0,4})(\.[0-9]{1,2})?$`)

func (m DemoMethod) Allows(usd string) bool {
	if !demoMoney.MatchString(m.MinUSD) || !demoMoney.MatchString(m.MaxUSD) || !demoMoney.MatchString(usd) {
		return false
	}
	low, _ := decimal.NewFromString(m.MinUSD)
	high, _ := decimal.NewFromString(m.MaxUSD)
	amount, _ := decimal.NewFromString(usd)
	return low.IsPositive() && high.LessThanOrEqual(decimal.NewFromInt(10000)) && amount.GreaterThanOrEqual(low) && amount.LessThanOrEqual(high)
}

// LiveDemo never puts private callback fields on the public wire. The caller
// projects only the method name and limits. An owner pause retains all orders.
func LiveDemo(ctx context.Context, tx *sql.Tx, username string, lock bool) (DemoPolicy, string, error) {
	p, err := demoPolicy(ctx, tx, lock)
	if err != nil || !p.Enabled {
		return DemoPolicy{}, "", err
	}
	projects, err := demoProjects(ctx, tx, username, p.Project)
	if err != nil || len(projects) != 1 {
		return DemoPolicy{}, "", err
	}
	p.Methods = slices.DeleteFunc(p.Methods, func(m DemoMethod) bool { return !slices.Contains(projects[0].Options, m.DemoOption) })
	return p, projects[0].Name, nil
}

func (s *Service) demoSettings(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 6*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	if c.Request.Method == http.MethodPost {
		var req struct {
			Revision *int64       `json:"revision"`
			Enabled  *bool        `json:"enabled"`
			Project  string       `json:"project"`
			Methods  []DemoMethod `json:"methods"`
		}
		if !decodeBounded(c, &req, 32<<10) || req.Revision == nil || req.Enabled == nil {
			invalid(c)
			return
		}
		if *req.Enabled {
			if !projectPattern.MatchString(req.Project) || len(req.Methods) == 0 || len(req.Methods) > 12 {
				invalid(c)
				return
			}
			var id string
			err = tx.QueryRowContext(ctx, `SELECT id FROM huetix_m0.projects WHERE id=$1 AND owner_username=$2 FOR UPDATE`, req.Project, s.config.Username).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				invalid(c)
				return
			}
			if err != nil {
				unavailable(c)
				return
			}
			projects, e := demoProjects(ctx, tx, s.config.Username, id)
			if e != nil || len(projects) != 1 {
				unavailable(c)
				return
			}
			seen := map[string]bool{}
			for _, m := range req.Methods {
				if seen[m.Method] || !m.Allows(m.MinUSD) || !slices.Contains(projects[0].Options, m.DemoOption) {
					invalid(c)
					return
				}
				seen[m.Method] = true
			}
			data, _ := json.Marshal(req.Methods)
			var updated int64
			if *req.Revision == 0 {
				err = tx.QueryRowContext(ctx, `INSERT INTO huetix_coss.demo_policy(revision,project_id,enabled,methods)
     VALUES(1,$1,true,$2) ON CONFLICT DO NOTHING RETURNING revision`, id, string(data)).Scan(&updated)
			} else {
				err = tx.QueryRowContext(ctx, `UPDATE huetix_coss.demo_policy SET revision=revision+1,project_id=$1,enabled=true,methods=$2
     WHERE singleton AND revision=$3 RETURNING revision`, id, string(data), *req.Revision).Scan(&updated)
			}
		} else {
			var updated int64
			err = tx.QueryRowContext(ctx, `UPDATE huetix_coss.demo_policy SET enabled=false,revision=revision+1 WHERE singleton AND revision=$1 RETURNING revision`, *req.Revision).Scan(&updated)
		}
		if errors.Is(err, sql.ErrNoRows) {
			failure(c, http.StatusConflict, "demo_changed")
			return
		}
		if err != nil {
			unavailable(c)
			return
		}
	}
	p, err := demoPolicy(ctx, tx, false)
	if err != nil {
		unavailable(c)
		return
	}
	projects, err := demoProjects(ctx, tx, s.config.Username, "")
	if err != nil {
		unavailable(c)
		return
	}
	if !s.installationOwner(c) || !s.commitSetupWrite(c, tx) {
		return
	}
	success(c, 200, struct {
		DemoPolicy
		Origin   string        `json:"origin"`
		Projects []DemoProject `json:"projects"`
	}{p, s.config.DemoOrigin, projects})
}
