package telegramdelivery

import (
	"strings"
	"testing"
)

func TestRenderLitecoinProjectNotices(t *testing.T) {
	job, route, _ := fixture()
	job.Method, job.AmountRaw = "litecoin.ltc", "8400000000000000"
	for _, locale := range []string{"en", "ru", "zh-CN"} {
		route.Locale = locale
		if m, ok := render(job.Event, route); !ok || !strings.Contains(m, "84000000 LTC") || !strings.Contains(m, "Litecoin") || strings.Contains(m, "BTC") {
			t.Fatal("wrong transparent Litecoin notice")
		}
	}
	job.AmountRaw = "8400000000000001"
	if _, ok := render(job.Event, route); ok {
		t.Fatal("accepted excess units")
	}
}

func TestRenderBitcoinProjectNotices(t *testing.T) {
	job, route, _ := fixture()
	job.Method = "bitcoin.btc"
	job.AmountRaw = "294"
	for _, tc := range []struct {
		locale, kind, amountLine string
	}{
		{"en", "invoice.created", "Amount due: 0.00000294 BTC\nNetwork: Bitcoin"},
		{"ru", "payment.confirmed", "Подтверждённая сумма: 0.00000294 BTC\nСеть: Bitcoin"},
		{"zh-CN", "payment.confirmed", "已确认金额：0.00000294 BTC\n网络：Bitcoin"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			route.Locale, route.Kind = tc.locale, tc.kind
			message, ok := render(job.Event, route)
			if !ok || !strings.Contains(message, tc.amountLine) || !strings.Contains(message, job.OrderRef) ||
				!strings.Contains(message, job.EventRef) || strings.Contains(message, "://") {
				t.Fatalf("invalid Bitcoin notice %q", message)
			}
		})
	}
	job.AmountRaw = "2100000000000000"
	if message, ok := render(job.Event, route); !ok || !strings.Contains(message, "21000000 BTC") {
		t.Fatalf("maximum display %q", message)
	}
	for _, bad := range []string{"2100000000000001", "293.5", "18446744073709551616"} {
		job.AmountRaw = bad
		if _, ok := render(job.Event, route); ok {
			t.Fatalf("unexpected raw amount %q accepted", bad)
		}
	}
	job.Method, job.AmountRaw = "bitcoin:regtest", "294"
	if _, ok := render(job.Event, route); ok {
		t.Fatal("regtest method entered the project template")
	}
}
