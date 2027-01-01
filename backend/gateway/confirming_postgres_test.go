package gateway

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/gateway/settlement"
)

func TestBuyerConfirmationCandidatesPostgres(t *testing.T) {
	socket := os.Getenv("HUETIX_SIMPLE_M0_CONFIRMING_TEST_SOCKET")
	if socket == "" {
		t.Skip("configure an empty disposable local confirmingtest PostgreSQL database")
	}
	if !strings.HasPrefix(socket, "/") || strings.ContainsAny(socket, " \t\r\n'\\") {
		t.Fatal("requires an absolute local socket directory")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	require := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	open := func(user string) *sql.DB {
		t.Helper()
		conn, err := database.Open(ctx, "host="+socket+" database=confirmingtest user="+user+" sslmode=disable")
		require(err)
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	admin := open("postgres")
	var fresh bool
	require(admin.QueryRowContext(ctx, "SELECT current_database()='confirmingtest' AND inet_server_addr() IS NULL AND to_regnamespace('huetix_m0') IS NULL").Scan(&fresh))
	if !fresh {
		t.Fatal("not an empty isolated confirming test database")
	}
	exec := func(stmt string, args ...any) {
		t.Helper()
		_, err := admin.ExecContext(ctx, stmt, args...)
		require(err)
	}
	role := fmt.Sprintf("confirming_fixture_%d", time.Now().UnixNano())
	exec("CREATE ROLE " + role + " LOGIN NOSUPERUSER NOINHERIT NOCREATEROLE NOCREATEDB")
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP OWNED BY " + role + "; DROP ROLE " + role); err != nil {
			t.Errorf("cannot remove fixture runtime role: %v", err)
		}
	})
	require(database.Migrate(ctx, admin, role, Migrations()))
	runtime := open(role)
	require(database.CheckRuntime(ctx, runtime, Migrations()))
	addrs := [2]string{"0x" + strings.Repeat("1", 40), "0x" + strings.Repeat("2", 40)}
	projects := [2]string{"prj_" + strings.Repeat("a", 32), "prj_" + strings.Repeat("b", 32)}
	for i, project := range projects {
		exec("INSERT INTO huetix_m0.projects(id,owner_username,name) VALUES($1,'fixture','confirmation fixture')", project)
		exec("INSERT INTO huetix_m0.recipients(address,project_id,start_height) VALUES($1,$2,101)", addrs[i], project)
		exec("INSERT INTO huetix_m0.callback_versions(project_id,version,destination,signing_key) VALUES($1,1,'https://example.com/paid','synthetic-confirming-secret')", project)
	}
	now := time.Now().UTC().Truncate(time.Second)
	issue := func(id, amount, policy, status string, p int, start, end time.Time) {
		t.Helper()
		exec(`INSERT INTO huetix_m0.orders(trade_id,project_id,external_order_id,chain_id,token_contract,recipient,payable_raw,
 price_usd,rate_usd_per_usdt,base_usdt,adjustment_usdt,payable_usdt,amount_policy,quote_source_version,quote_observed_at,payment_url,
 start_height,callback_version,created_at,expires_at,status)
 VALUES($1,$2,$1,56,$3,$4,$5::numeric*1000000000000000000,12.30,1,CASE WHEN $6=$10 THEN $5::numeric END,CASE WHEN $6=$10 THEN 0 END,
 $5::numeric,$6,'synthetic',statement_timestamp(),'https://checkout.example.com/pay/checkout/'||$1,101,1,$7,$8,$9)`,
			id, projects[p], orderstore.TokenContract, addrs[p], amount, policy, start, end, status, orderstore.AmountPolicy)
	}
	liveStart := now.Add(-time.Minute + 125*time.Millisecond)
	liveEnd := now.Add(18*time.Minute + 250*time.Millisecond)
	issue("AAAAAAAAAAAAAAAAAA", "1.234567890123456789", settlement.LegacyPolicy, "waiting", 0, liveStart, liveEnd)
	issue("BBBBBBBBBBBBBBBBBB", "12.31", orderstore.AmountPolicy, "waiting", 1, now.Add(-time.Minute), now.Add(19*time.Minute))
	issue("CCCCCCCCCCCCCCCCCC", "2.31", settlement.LegacyPolicy, "waiting", 0, liveStart, liveEnd)
	issue("DDDDDDDDDDDDDDDDDD", "2.31", settlement.LegacyPolicy, "paid", 0, liveStart.Add(-time.Second), liveEnd)
	issue("EEEEEEEEEEEEEEEEEE", "1.234567890123456789", settlement.LegacyPolicy, "cancelled", 0, liveStart.Add(-time.Hour), liveStart)
	issue("FFFFFFFFFFFFFFFFFF", "5.31", settlement.LegacyPolicy, "waiting", 0, now.Add(-2*time.Hour), now.Add(-time.Hour))
	candidates, err := buyerConfirmationCandidates(ctx, runtime)
	require(err)
	if len(candidates) != 2 {
		t.Fatalf("wanted two exact independently actionable candidates, got %d", len(candidates))
	}
	for _, c := range candidates {
		switch c.TradeID {
		case "AAAAAAAAAAAAAAAAAA":
			if c.Recipient != addrs[0] || c.RawAmount != "1234567890123456789" || c.StartHeight != 101 ||
				!c.CreatedAt.Equal(liveStart) || !c.ExpiresAt.Equal(liveEnd) || !c.LegacyWholeSecond {
				t.Fatal("legacy projection altered a saved decimal or time")
			}
		case "BBBBBBBBBBBBBBBBBB":
			if c.Recipient != addrs[1] || c.RawAmount != "12310000000000000000" || c.LegacyWholeSecond {
				t.Fatal("new projection altered candidate or crossed projects")
			}
		default:
			t.Fatal("overlapping, terminal or expired invoice was eligible")
		}
	}
	for i := 0; i < buyerConfirmationLimit; i++ {
		issue(fmt.Sprintf("T%017d", i), fmt.Sprintf("%d.01", i+100), settlement.LegacyPolicy, "waiting", 1, liveStart, liveEnd)
	}
	if candidates, err = buyerConfirmationCandidates(ctx, runtime); !errors.Is(err, errConfirmationCapacity) || len(candidates) != 0 {
		t.Fatalf("overflow must omit the entire hint snapshot: %d, %v", len(candidates), err)
	}
}
