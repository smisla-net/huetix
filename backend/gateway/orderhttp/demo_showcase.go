package orderhttp

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// A separate, read-only daily snapshot. No SQL connection, QR or checkout
// identifier exists in this data source. NewHTTP constructs it only for demo.
type showcase struct {
	sync.Mutex
	day  time.Time
	data showcaseSnapshot
}

type showcaseProject struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Domain string `json:"domain"`
}

type showcaseOrder struct {
	Trade        string     `json:"trade"`
	ID           string     `json:"id"`
	Project      string     `json:"project"`
	CreatedAt    time.Time  `json:"created_at"`
	IncludedAt   *time.Time `json:"included_at,omitempty"`
	ExpiresAt    time.Time  `json:"expires_at"`
	Method       string     `json:"method"`
	AmountUSD    string     `json:"amount_usd"`
	CryptoAmount string     `json:"crypto_amount"`
	Amount       string     `json:"amount"`
	Currency     string     `json:"currency"`
	Status       string     `json:"status"`
	Webhook      string     `json:"webhook"`
}

type showcaseSnapshot struct {
	AsOf     string            `json:"as_of"`
	Projects []showcaseProject `json:"projects"`
	Orders   []showcaseOrder   `json:"orders"`
	Pinned   []showcaseOrder   `json:"pinned_orders"`
}

var showcaseMethods = []string{"usdt.bep20", "usdt.ton", "usdt.trc20", "bitcoin.btc", "usdt.erc20", "ethereum.eth", "usdc.erc20", "ton.gram", "bsc.bnb", "tron.trx", "litecoin.ltc", "usdc.bep20"}

func newShowcase() *showcase { return &showcase{} }

// The immutable snapshot contains no guest invoices.
func (s *showcase) snapshot() showcaseSnapshot {
	s.Lock()
	defer s.Unlock()
	now := time.Now().UTC()
	day := now.Truncate(24 * time.Hour)
	if !day.Equal(s.day) {
		s.data = demoHistory(day, now.Sub(day))
		s.day = day
	}
	return s.data
}

func (s *showcase) read(c *gin.Context) {
	c.JSON(200, s.snapshot())
}

func demoHistory(today time.Time, elapsed time.Duration) showcaseSnapshot {
	projects := []showcaseProject{
		{"atlas", "Atlas Cloud", "atlas.example"},
		{"mono", "Mono Studio", "mono.example"},
		{"orbit", "Orbit Courses", "orbit.example"},
	}
	orders := []showcaseOrder{}
	money := func(cents int) string { return fmt.Sprintf("%d.%02d", cents/100, cents%100) }
	for i := 0; i < 30; i++ {
		day := today.AddDate(0, 0, -i)
		random := rand.New(rand.NewPCG(uint64(day.Unix()), 83))
		ids := rand.New(rand.NewPCG(uint64(day.Unix()), 31))
		count := 4 + random.IntN(5)
		if day.Weekday() == time.Sunday {
			count = 3
		}
		if day.Weekday() == time.Friday {
			count += 5
		}
		for n := 0; n < count; n++ {
			p := random.IntN(len(projects))
			amount := []int{900, 2900, 4900, 7900, 13500, 24900}[random.IntN(6)]
			original, currency := amount, "USD"
			if p == 1 {
				currency = "EUR"
				original = amount
				amount = amount * 108 / 100
			}
			status, webhook := "paid", "delivered"
			switch {
			case i == 0 && n < 2:
				status, webhook = "pending", "none"
			case random.IntN(6) == 0:
				status, webhook = "expired", "none"
			case random.IntN(12) == 0:
				status, webhook = "cancelled", "none"
			case random.IntN(9) == 0:
				webhook = "retry"
			}
			at := day.Add(time.Duration((count-1-n)*1350/count) * time.Minute)
			if i == 0 {
				at = day.Add(elapsed * time.Duration(count-n) / time.Duration(count+1)).Truncate(time.Second)
			}
			method := showcaseMethods[random.IntN(len(showcaseMethods))]
			expires := at.Add(20 * time.Minute)
			var included *time.Time
			switch status {
			case "pending":
				expires = at.Add(24 * time.Hour)
			case "paid":
				block := at.Add(time.Duration(60+n*5) * time.Second)
				if now := today.Add(elapsed); block.After(now) {
					block = now
				}
				included = &block
			case "expired":
				if now := today.Add(elapsed); expires.After(now) {
					expires = now
				}
			}
			orders = append(orders, showcaseOrder{
				Trade: fmt.Sprintf("HX%016X", ids.Uint64()), ExpiresAt: expires, IncludedAt: included,
				ID:      fmt.Sprintf("EX-%s-%02d", day.Format("060102"), count-n),
				Project: projects[p].ID, CreatedAt: at,
				Method: method, CryptoAmount: showcaseCryptoAmount(method, amount),
				AmountUSD: money(amount), Amount: money(original),
				Currency: currency, Status: status, Webhook: webhook,
			})
		}
	}
	return showcaseSnapshot{AsOf: today.Format("2006-01-02"), Projects: projects, Orders: orders, Pinned: demoPinned(today.Add(elapsed), projects)}
}

// Keep example IDs stable when the daily history rolls over. Examples are
// synthetic display rows even when the guest projects them into the demo shop.
func demoPinned(now time.Time, projects []showcaseProject) []showcaseOrder {
	methods := []string{"usdt.bep20", "usdt.ton", "tron.trx", "ethereum.eth", "bitcoin.btc", "litecoin.ltc"}
	statuses := []string{"paid", "pending", "paid", "paid", "expired", "cancelled"}
	prices := []int{2900, 4900, 3500, 7900, 13500, 24900}
	orders := make([]showcaseOrder, 0, len(methods))
	for i, method := range methods {
		cents := prices[i]
		money := fmt.Sprintf("%d.%02d", cents/100, cents%100)
		at := now.Truncate(time.Minute).Add(-time.Duration(i+1) * time.Minute)
		expires := at.Add(20 * time.Minute)
		webhook := "none"
		var included *time.Time
		if statuses[i] == "paid" {
			stamp := at.Add(30 * time.Second)
			included = &stamp
			webhook = "delivered"
		}
		if statuses[i] == "pending" {
			expires = at.Add(24 * time.Hour)
		}
		if statuses[i] == "expired" {
			expires = at.Add(time.Minute)
		}
		orders = append(orders, showcaseOrder{
			Trade: fmt.Sprintf("HX%016X", i+1), ID: fmt.Sprintf("EX-%03d", i+1), Project: projects[i%len(projects)].ID,
			CreatedAt: at, IncludedAt: included, ExpiresAt: expires, Method: method,
			AmountUSD: money, Amount: money, CryptoAmount: showcaseCryptoAmount(method, cents), Currency: "USD", Status: statuses[i], Webhook: webhook,
		})
	}
	return orders
}

// The showcase has a simulated market independent of real provider prices and
// recipient accounts. Native amounts are generated from the saved example USD
// amount using integer arithmetic, never from a live payment or wallet.
func showcaseCryptoAmount(method string, usdCents int) string {
	usdPerCoinCents := 100
	switch method {
	case "bsc.bnb":
		usdPerCoinCents = 65000
	case "ethereum.eth":
		usdPerCoinCents = 310000
	case "bitcoin.btc":
		usdPerCoinCents = 9500000
	case "litecoin.ltc":
		usdPerCoinCents = 8500
	case "ton.gram":
		usdPerCoinCents = 260
	case "tron.trx":
		usdPerCoinCents = 28
	}
	atoms := int64(usdCents) * 100000000 / int64(usdPerCoinCents)
	if method == "tron.trx" {
		// TRX is denominated in sun, with six decimal places.
		atoms -= atoms % 100
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%d.%08d", atoms/100000000, atoms%100000000), "0"), ".")
}
