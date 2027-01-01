package gateway

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

const (
	checkoutSupportOptIn      = "HUETIX_M0_CHECKOUT_SUPPORT"
	checkoutSupportSocket     = "HUETIX_M0_CHECKOUT_SUPPORT_SOCKET"
	checkoutSupportDatabase   = "HUETIX_M0_CHECKOUT_SUPPORT_DATABASE"
	checkoutSupportRole       = "HUETIX_M0_CHECKOUT_SUPPORT_ROLE"
	checkoutSupportReadV2     = "HUETIX_M0_CHECKOUT_SUPPORT_READ_RECEIPTS_V2"
	checkoutSupportLifecycle  = "HUETIX_M0_CHECKOUT_SUPPORT_LIFECYCLE_V3"
	checkoutSupportSocketFile = ".s.PGSQL.5432"
	checkoutSupportSocketPort = 5432
)

var checkoutSupportDBIdent = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// ConfigureCheckoutSupportProcess is the ordinary startup selection. OFF does
// not inspect settings or open a pool. ON uses a separately provisioned
// PostgreSQL Unix peer role; no DSN, password, new grants, automatic role or
// fallback to the payment pool may enter this path.
func ConfigureCheckoutSupportProcess(ctx context.Context, paymentDB *sql.DB, cfg HTTPConfig,
	getenv func(string) string) (HTTPConfig, *CheckoutSupportInstallation, error) {
	cfg.CheckoutSupport = nil
	if getenv == nil {
		return cfg, nil, nil
	}
	switch getenv(checkoutSupportOptIn) {
	case "", "0":
		return cfg, nil, nil
	case "1":
	default:
		return cfg, nil, errCheckoutSupportWebAdmission
	}
	lifecycle, receipts, valid := selectCheckoutSupportExtras(getenv(checkoutSupportLifecycle), getenv(checkoutSupportReadV2))
	if !valid {
		return cfg, nil, errCheckoutSupportWebAdmission
	}
	c, err := checkoutSupportPeerConnector(getenv(checkoutSupportSocket), getenv(checkoutSupportDatabase), getenv(checkoutSupportRole))
	if err != nil {
		return cfg, nil, errCheckoutSupportWebAdmission
	}
	inst, err := openCheckoutSupportInstallation(ctx, paymentDB, cfg, true, lifecycle, c)
	if err != nil {
		return cfg, nil, errCheckoutSupportWebAdmission
	}
	selected, err := inst.Select(paymentDB, cfg)
	if err != nil {
		_ = inst.Close()
		return cfg, nil, errCheckoutSupportWebAdmission
	}
	// Only this operator selection can request receipts in the ordinary
	// process. Keep the installation's original v2 authority unchanged.
	// The paired probes in prepareCheckoutSupportComposition still decide
	// whether both sides mount. Any other value leaves receipts off.
	if selected.CheckoutSupport != nil && receipts {
		web := *selected.CheckoutSupport
		web.buyerReceipts, web.ownerReceipts = true, true
		selected.CheckoutSupport = &web
	}
	return selected, inst, nil
}

// There is no mixed profile or fallback to another store. Keep the
// existing receipt rule: only the exact value 1 requests receipts.
func selectCheckoutSupportExtras(lifecycleFlag, receiptFlag string) (lifecycle, receipts, valid bool) {
	switch lifecycleFlag {
	case "", "0":
		return false, receiptFlag == "1", true
	case "1":
		if receiptFlag == "1" {
			return false, false, false
		}
		return true, false, true
	default:
		return false, false, false
	}
}

func protectedCheckoutSupportSocket(dir string) bool {
	if runtime.GOOS != "linux" || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || len(dir) > 90 || dir == "/" {
		return false
	}
	phys, err := filepath.EvalSymlinks(dir)
	info, statErr := os.Lstat(dir)
	if err != nil || statErr != nil || phys != dir || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return false
	}
	socket, err := os.Lstat(filepath.Join(dir, checkoutSupportSocketFile))
	return err == nil && socket.Mode()&os.ModeSocket != 0
}

func checkoutSupportPeerConnector(dir, database, role string) (driver.Connector, error) {
	if !checkoutSupportDBIdent.MatchString(database) || !checkoutSupportDBIdent.MatchString(role) ||
		role == "postgres" || !protectedCheckoutSupportSocket(dir) {
		return nil, errCheckoutSupportWebAdmission
	}
	query := url.Values{"host": {dir}, "port": {"5432"}, "sslmode": {"disable"},
		"passfile": {"/dev/null"}, "servicefile": {"/dev/null"}, "connect_timeout": {"3"}}
	u := url.URL{Scheme: "postgresql", Host: "localhost", User: url.User(role), Path: "/" + database, RawQuery: query.Encode()}
	cfg, err := pgx.ParseConfig(u.String())
	if err != nil || cfg == nil || cfg.Host != dir || cfg.Port != checkoutSupportSocketPort || cfg.User != role ||
		cfg.Database != database || cfg.Password != "" || cfg.TLSConfig != nil || len(cfg.Fallbacks) != 0 ||
		cfg.OAuthTokenProvider != nil {
		return nil, errCheckoutSupportWebAdmission
	}
	cfg.RuntimeParams = map[string]string{"search_path": "pg_catalog,pg_temp", "application_name": "huetix-checkout-support"}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
	socket := filepath.Join(dir, checkoutSupportSocketFile)
	cfg.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		if network != "unix" || address != socket || !protectedCheckoutSupportSocket(dir) {
			return nil, errCheckoutSupportWebAdmission
		}
		return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", socket)
	}
	cfg.ValidateConnect = func(parent context.Context, conn *pgconn.PgConn) error {
		ctx, cancel := context.WithTimeout(parent, 2*time.Second)
		defer cancel()
		if conn == nil || conn.TxStatus() != 'I' || !protectedCheckoutSupportSocket(dir) {
			return errCheckoutSupportWebAdmission
		}
		v := conn.ExecParams(ctx, checkoutSupportPeerSQL, [][]byte{[]byte(database), []byte(role)}, nil, nil, nil).Read()
		if v.Err != nil || len(v.Rows) != 1 || len(v.Rows[0]) != 1 || string(v.Rows[0][0]) != "t" {
			return errCheckoutSupportWebAdmission
		}
		return nil
	}
	return stdlib.GetConnector(*cfg), nil
}

const checkoutSupportPeerSQL = `
SELECT pg_catalog.current_database()=$1 AND current_user=$2 AND current_user=session_user
 AND pg_catalog.left(system_user,5)='peer:' AND pg_catalog.length(system_user)>5
 AND pg_catalog.inet_server_addr() IS NULL AND pg_catalog.inet_client_addr() IS NULL
 AND NOT pg_catalog.pg_is_in_recovery()
`
