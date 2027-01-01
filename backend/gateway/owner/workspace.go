package owner

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/smisla-net/huetix/backend/gateway/linkv2"
	"image/jpeg"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const PayLinksSchema = `
CREATE TABLE huetix_m0.paylinks(
 id text PRIMARY KEY CHECK (id ~ '^[a-f0-9]{64}$'),
 project_id text NOT NULL REFERENCES huetix_m0.projects(id),owner_username text NOT NULL,
 request_id text NOT NULL CHECK (request_id ~ '^[a-f0-9]{32}$'),methods text NOT NULL,fixed_amount text,
 expires_at timestamptz NOT NULL DEFAULT (clock_timestamp()+interval '24 hours'),
 checkout_host text, routes jsonb NOT NULL DEFAULT '{}', details jsonb NOT NULL DEFAULT '{}',
 selected_method text,selected_amount text,trade_id text, UNIQUE(project_id,request_id),
 CHECK ((selected_method IS NULL)=(selected_amount IS NULL)),
 CHECK (trade_id IS NULL OR (selected_method IS NOT NULL AND trade_id ~ '^[A-Za-z0-9]{18}$')));
`

const WorkspaceSchema = demoSchema + DutySchema + ProjectInfoSchema + OperationsSchema + StaffSchema + AudienceSchema + PayLinksSchema + linkv2.Schema + `
CREATE INDEX paylinks_by_trade ON huetix_m0.paylinks(trade_id) WHERE trade_id IS NOT NULL;
CREATE UNIQUE INDEX direct_link_request ON huetix_m0.paylinks(owner_username,request_id) WHERE routes <> '{}'::jsonb;
GRANT SELECT,INSERT,UPDATE(selected_method,selected_amount,trade_id) ON huetix_m0.paylinks TO huetix_runtime;

CREATE TABLE huetix_coss.preferences(
 scope text NOT NULL, section text NOT NULL, revision bigint NOT NULL CHECK(revision>0),
 settings jsonb NOT NULL, sealed bytea, changed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(scope,section));
GRANT SELECT,INSERT,UPDATE ON huetix_coss.preferences TO huetix_runtime;
CREATE TABLE huetix_coss.conversations(
 id text PRIMARY KEY, project_id text NOT NULL REFERENCES huetix_m0.projects(id),
 trade text NOT NULL, client bytea NOT NULL, closed boolean NOT NULL DEFAULT false,
 touched timestamptz NOT NULL DEFAULT clock_timestamp(), UNIQUE(trade,client));
CREATE TABLE huetix_coss.messages(
 client_message text CHECK (client_message ~ '^[a-f0-9]{32}$'),
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, conversation text NOT NULL REFERENCES huetix_coss.conversations(id),
 buyer boolean NOT NULL, body text NOT NULL, photo text NOT NULL, seen boolean NOT NULL DEFAULT false,
 sent timestamptz NOT NULL DEFAULT clock_timestamp());
CREATE UNIQUE INDEX chat_client_message ON huetix_coss.messages(conversation,buyer,client_message) WHERE client_message IS NOT NULL;
CREATE INDEX chat_history ON huetix_coss.messages(conversation,id);
CREATE INDEX chat_inbox ON huetix_coss.conversations(project_id,touched DESC);
GRANT SELECT,INSERT,UPDATE ON huetix_coss.conversations TO huetix_runtime;
GRANT SELECT,INSERT,UPDATE(seen) ON huetix_coss.messages TO huetix_runtime;
CREATE TABLE huetix_coss.telegram_queue(
 scope text NOT NULL,revision bigint NOT NULL,trade text NOT NULL,event text NOT NULL,target text NOT NULL,
 attempts integer NOT NULL DEFAULT 0,due timestamptz NOT NULL DEFAULT clock_timestamp(), sent timestamptz,
 PRIMARY KEY(scope,revision,trade,event,target));
GRANT SELECT,INSERT,UPDATE ON huetix_coss.telegram_queue TO huetix_runtime;
CREATE INDEX telegram_queue_trade ON huetix_coss.telegram_queue(trade,scope);
CREATE INDEX telegram_queue_due ON huetix_coss.telegram_queue(due) WHERE sent IS NULL AND attempts<5;
CREATE TABLE huetix_coss.command_bots (
 scope text PRIMARY KEY, revision bigint NOT NULL, bot text UNIQUE, cursor_id bigint NOT NULL DEFAULT 0);
GRANT SELECT,INSERT,UPDATE ON huetix_coss.command_bots TO huetix_runtime;
`

type MarketRate struct {
	Rate     string    `json:"rate"`
	Source   string    `json:"source"`
	Observed time.Time `json:"observed"`
}
type publicBrand struct {
	HelpURL     string `json:"help_url,omitempty"`
	ReturnURL   string `json:"return_url,omitempty"`
	Title       string `json:"title"`
	Accent      string `json:"accent"`
	Language    string `json:"language"`
	Logo        string `json:"logo"`
	Purpose     bool   `json:"purpose"`
	HidePurpose bool   `json:"hide_purpose"`
	Support     bool   `json:"support"`
}

func (b publicBrand) validLinks() bool {
	for _, link := range []string{b.HelpURL, b.ReturnURL} {
		if link != "" && (len(link) > 512 || !validDestination(link)) {
			return false
		}
	}
	return true
}

type workspacePrefs struct {
	ChannelOptions
	Revision int64 `json:"revision"`
	publicBrand
	Previous *publicBrand   `json:"previous,omitempty"`
	Audience bool           `json:"audience"`
	Chat     string         `json:"chat"`
	Created  bool           `json:"created"`
	Paid     bool           `json:"paid"`
	Enabled  bool           `json:"enabled"`
	Commands bool           `json:"commands"`
	Token    string         `json:"token,omitempty"`
	Rules    map[string]int `json:"rules,omitempty"`
}

var workspaceMethod = regexp.MustCompile(`^(usdt\.(bep20|erc20|trc20|ton)|usdc\.(bep20|erc20)|bnb\.bsc|bsc\.bnb|ton\.(ton|gram)|tron\.trx|ethereum\.eth|bitcoin\.btc|litecoin\.ltc)$`)

func VerifyWorkspace(ctx context.Context, db *sql.DB) error {
	var ready bool
	err := db.QueryRowContext(ctx, `SELECT has_table_privilege('huetix_coss.link_contracts','SELECT') AND has_table_privilege('huetix_coss.link_contracts','INSERT')
 AND NOT has_table_privilege('huetix_coss.link_contracts','UPDATE,DELETE') AND has_column_privilege('huetix_coss.owner_factor','password_hash','SELECT') AND bool_and(has_table_privilege(rel,'SELECT') AND has_table_privilege(rel,'INSERT')
 AND has_any_column_privilege(rel,'UPDATE') AND NOT has_table_privilege(rel,'DELETE')) FROM unnest(ARRAY[
 'huetix_m0.paylinks','huetix_coss.owner_factor','huetix_coss.preferences','huetix_coss.conversations',
 'huetix_coss.staff_access','huetix_coss.checkout_request_days','huetix_coss.messages','huetix_coss.telegram_queue','huetix_coss.command_bots']) AS required(rel)`).Scan(&ready)
	if err != nil || !ready {
		return errors.New("missing workspace schema or runtime grants")
	}
	return nil
}
func (s *Service) mountWorkspace(g *gin.RouterGroup, e *gin.Engine) {
	for _, prefix := range []string{"", "/projects/:project_id"} {
		sections := []string{"alerts", "rates"}
		if prefix != "" {
			sections = []string{"profile", "telegram", "rates"}
		}
		for _, section := range sections {
			h := func(c *gin.Context) { s.preferences(c, section) }
			g.GET(prefix+"/"+section, h)
			g.POST(prefix+"/"+section, h)
		}
		g.GET(prefix+"/balances", s.balances)
		g.POST(prefix+"/balances", s.balances)
		g.GET(prefix+"/inbox", s.inbox)
		g.POST(prefix+"/inbox", s.inbox)
		g.POST(prefix+"/reply", s.reply)
	}
	g.GET("/projects/:project_id/command-access", s.commandStaff)
	g.POST("/projects/:project_id/command-access", s.commandStaff)
	s.mountOperations(g)
	s.mountRateWorkspace(g)
	g.GET("/standalone", s.directLinks)
	g.POST("/standalone", s.directLink)
	e.POST("/api/portal/direct/:id", noStore, noQuery, s.directReceipt)
	// Orders already in the outbox retain their original destination.
	e.POST("/api/coss/direct/:id", noStore, noQuery, s.directReceipt)
	e.POST("/api/portal/staff/support", noStore, noQuery, s.staffSupport)
	g.GET("/projects/:project_id/about", s.projectInfo)
	g.POST("/projects/:project_id/about", s.projectInfo)
	g.GET("/inbox-count", s.inboxCount)
	g.GET("/overview-activity", s.workspaceOverviewActivity)
	g.POST("/project-index", s.projectIndex)
	g.POST("/order-index", s.orderIndex)
	g.POST("/unselected-links", s.unselectedLinks)
	g.POST("/unselected-links/confirm", s.confirmUnselectedLink)
	g.POST("/projects/:project_id/recipient-history", s.recipientHistory)
	g.POST("/projects/:project_id/order-facts", s.orderFacts)
	g.POST("/projects/:project_id/order-review", s.orderReview)
	g.GET("/diagnostics", s.diagnostics)
	g.POST("/alerts/test", s.testOperatorAlert)
	g.GET("/staff", s.staff)
	g.POST("/staff", s.staff)
	g.POST("/projects/:project_id/audience", s.workspaceAudience)
	e.POST("/api/portal/staff/integration", noStore, noQuery, s.staffIntegration)
	e.POST("/api/portal/staff/orders", noStore, noQuery, s.staffOrders)
	g.GET("/reserve", s.reserve)
	g.POST("/reserve", s.reserve)
	g.POST("/import", s.importCatalog)
	g.GET("/projects/:project_id/wallets", s.walletReceipts)
	b := e.Group("/api/portal/checkout/:trade", noStore, noQuery)
	b.GET("/brand", s.contact)
	b.POST("/contact", s.contact)
}

func (s *Service) workspaceAccess(c *gin.Context) bool {
	return s.installationOwner(c) && (c.Param("project_id") == "" || s.ownsProject(c))
}
func readPrefs(ctx context.Context, db *sql.DB, scope, section string) (p workspacePrefs, secret []byte, err error) {
	var raw []byte
	err = db.QueryRowContext(ctx, `SELECT settings,sealed FROM huetix_coss.preferences WHERE scope=$1 AND section=$2`, scope, section).Scan(&raw, &secret)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &p)
	}
	return
}
func cleanPhoto(encoded string, max int) (string, bool) {
	if encoded == "" {
		return "", true
	}
	b, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", false
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(b))
	if err != nil || cfg.Width > max || cfg.Height > max {
		return "", false
	}
	img, err := jpeg.Decode(bytes.NewReader(b))
	if err != nil {
		return "", false
	}
	var out bytes.Buffer
	if jpeg.Encode(&out, img, &jpeg.Options{Quality: 85}) != nil {
		return "", false
	}
	return base64.StdEncoding.EncodeToString(out.Bytes()), true
}
func (s *Service) preferences(c *gin.Context, section string) {
	if !s.workspaceAccess(c) {
		return
	}
	ctx := c.Request.Context()
	scope := c.Param("project_id")
	p, secret, err := readPrefs(ctx, s.db, scope, section)
	if err != nil {
		unavailable(c)
		return
	}
	if c.Request.Method == "POST" {
		var req workspacePrefs
		if !decodeBounded(c, &req, 128<<10) || req.Revision != p.Revision {
			invalid(c)
			return
		}
		next := workspacePrefs{Revision: p.Revision + 1}
		switch section {
		case "profile":
			if !req.validLinks() || (req.Title != "" && !displayText(req.Title, 64)) || !oneOf(req.Accent, "", "blue", "green", "purple", "orange") || !oneOf(req.Language, "", "ru", "en", "zh") {
				invalid(c)
				return
			}
			var ok bool
			req.Logo, ok = cleanPhoto(req.Logo, 192)
			if !ok {
				invalid(c)
				return
			}
			next.publicBrand = req.publicBrand
			previous := p.publicBrand
			next.Previous = &previous
			next.Audience = req.Audience
		case "rates":
			for k, v := range req.Rules {
				if !workspaceMethod.MatchString(k) || v < -5000 || v > 5000 {
					invalid(c)
					return
				}
			}
			next.Rules = req.Rules
		default:
			if !s.configureChannel(c, scope, req, p, &next, &secret) {
				return
			}
		}
		raw, _ := json.Marshal(next)
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			unavailable(c)
			return
		}
		defer tx.Rollback()
		var version int64
		err = tx.QueryRowContext(ctx, `INSERT INTO huetix_coss.preferences(scope,section,revision,settings,sealed)
 VALUES($1,$2,$3,$4,$5) ON CONFLICT(scope,section) DO UPDATE SET
 revision=excluded.revision,settings=excluded.settings,sealed=excluded.sealed,changed_at=clock_timestamp()
 WHERE preferences.revision=excluded.revision-1 RETURNING revision`, scope, section, next.Revision, string(raw), secret).Scan(&version)
		if err != nil {
			unavailable(c)
			return
		}
		if section == "telegram" {
			var bot any
			if next.Commands {
				box, e := botCipher(s.config.Sources.Key)
				if e != nil || len(secret) < box.Overhead() {
					unavailable(c)
					return
				}
				plain, e := box.Open(nil, nil, secret, []byte(scope+":"+next.Chat))
				if e != nil {
					unavailable(c)
					return
				}
				bot, _, _ = strings.Cut(string(plain), ":")
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO huetix_coss.command_bots(scope,revision,bot) VALUES($1,$2,$3)
 ON CONFLICT(scope) DO UPDATE SET revision=excluded.revision,bot=excluded.bot,
 cursor_id=CASE WHEN excluded.bot=command_bots.bot THEN command_bots.cursor_id ELSE 0 END`, scope, version, bot); err != nil {
				invalid(c)
				return
			}
		}
		if !s.commitSetupWrite(c, tx) {
			return
		}
		p = next
	}
	if section == "telegram" && s.config.InvoiceOnlyCheckout {
		p.Links = false
	}
	result := gin.H{"settings": p, "configured": len(secret) > 0, "checkout": s.config.CheckoutOrigin}
	if section == "rates" {
		if scope != "" {
			global, _, err := readPrefs(ctx, s.db, "", "rates")
			if err != nil {
				unavailable(c)
				return
			}
			result["defaults"] = global.Rules
		}
		result["market"] = s.config.Sources.Market(ctx)
	}
	if section == "alerts" || section == "telegram" {
		var count, failed int
		if s.db.QueryRowContext(ctx, `SELECT count(sent),count(*) FILTER(WHERE sent IS NULL AND attempts>=5) FROM huetix_coss.telegram_queue WHERE scope=$1 AND revision=$2`, scope, p.Revision).Scan(&count, &failed) != nil {
			unavailable(c)
			return
		}
		if section == "alerts" {
			result["incidents"] = s.incidentHistory(ctx, p.Revision)
		}
		result["delivered"] = count
		result["failed"] = failed
	}
	if s.workspaceAccess(c) {
		success(c, 200, result)
	}
}
func oneOf(s string, values ...string) bool {
	for _, v := range values {
		if s == v {
			return true
		}
	}
	return false
}

func (s *Service) diagnostics(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	ctx := c.Request.Context()
	var projects, orders, paid int
	if s.db.QueryRowContext(ctx, `SELECT count(DISTINCT p.id),count(o.trade_id),count(*) FILTER(WHERE o.status='paid')
 FROM huetix_m0.projects p LEFT JOIN (SELECT project_id,trade_id,status FROM huetix_m0.orders UNION ALL
 SELECT i.project_id,i.trade_id,CASE WHEN EXISTS(SELECT FROM huetix_utxo.callback_outbox b WHERE b.trade_id=i.trade_id) THEN 'paid' ELSE 'waiting' END FROM huetix_utxo.invoices i) o ON o.project_id=p.id
 WHERE p.owner_username=$1`, s.config.Username).Scan(&projects, &orders, &paid) != nil {
		unavailable(c)
		return
	}
	sources, err := s.config.Sources.Read(ctx)
	if err != nil {
		unavailable(c)
		return
	}
	if s.installationOwner(c) {
		success(c, 200, gin.H{"projects": projects, "orders": orders, "paid": paid, "sources": sources, "checkout": s.config.CheckoutOrigin, "admin": s.config.Origin, "time": time.Now().UTC()})
	}
}

func (s *Service) importCatalog(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	var input struct {
		Names []string `json:"names"`
	}
	if !decodeBounded(c, &input, 32768) || len(input.Names) == 0 || len(input.Names) > 100 {
		invalid(c)
		return
	}
	ctx := c.Request.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(436725039)`); err != nil {
		unavailable(c)
		return
	}
	count := 0
	for _, name := range input.Names {
		if !displayText(name, 48) || strings.ContainsAny(name, "<>") {
			invalid(c)
			return
		}
		id, err := randomID("prj_", 16)
		if err != nil {
			unavailable(c)
			return
		}
		r, err := tx.ExecContext(ctx, `INSERT INTO huetix_m0.projects(id,owner_username,name)
 SELECT $1,$2,$3 WHERE NOT EXISTS(SELECT FROM huetix_m0.projects WHERE owner_username=$2 AND name=$3)`, id, s.config.Username, name)
		if err != nil {
			unavailable(c)
			return
		}
		n, _ := r.RowsAffected()
		count += int(n)
	}
	if s.commitSetupWrite(c, tx) {
		success(c, http.StatusOK, gin.H{"created": count})
	}
}

func (s *Service) walletReceipts(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	// Order terms constrain payable_raw to an integer and identify exactly one
	// saved receiving address. UTXO stores integer atoms and one outbox row per
	// paid invoice. Strip numeric display scale only after the exact sum.
	rows, err := s.db.QueryContext(c.Request.Context(), `SELECT method,address,trunc(sum(raw))::text,count(*) FROM (
 SELECT method,coalesce(recipient,ton_friendly,tron_recipient_base58,eth_recipient_display) address,payable_raw raw
 FROM huetix_m0.orders WHERE project_id=$1 AND status='paid'
 UNION ALL
 SELECT i.method,i.address,i.atoms FROM huetix_utxo.invoices i
 WHERE i.project_id=$1 AND EXISTS (SELECT FROM huetix_utxo.callback_outbox o WHERE o.trade_id=i.trade_id)
 ) x GROUP BY method,address ORDER BY method,address`, c.Param("project_id"))
	if err != nil {
		unavailable(c)
		return
	}
	defer rows.Close()
	data := []gin.H{}
	for rows.Next() {
		var method, address, amount string
		var count int
		if rows.Scan(&method, &address, &amount, &count) != nil {
			unavailable(c)
			return
		}
		data = append(data, gin.H{"method": method, "address": address, "atomic": amount, "count": count})
	}
	if rows.Err() != nil {
		unavailable(c)
		return
	}
	rows.Close()
	if s.workspaceAccess(c) {
		success(c, 200, data)
	}
}
