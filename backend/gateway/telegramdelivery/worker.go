// Package telegramdelivery delivers project facts. It cannot mutate an invoice,
// webhook or credit and has no default destination or operator-channel fallback.
package telegramdelivery

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const MaxAttempts = 5

var (
	ErrRevoked    = errors.New("telegram_route_revoked")
	ErrStore      = errors.New("telegram_delivery_store")
	ErrLease      = errors.New("telegram_delivery_lease")
	ErrConfig     = errors.New("telegram_delivery_config")
	ErrCredential = errors.New("telegram_bot_credential_invalid")
)

type Identity struct {
	ProjectID, DestinationID, Kind string
	Revision                       int64
}
type Route struct {
	Identity
	ChatID, ThreadID, BotID, CredentialGeneration int64
	BotMode, Locale                               string
}
type Event struct {
	OrderRef, EventRef, Method, AmountRaw string
	OccurredAt                            time.Time
}
type Job struct {
	Identity
	Event
	Lease   string
	Attempt int
}

const (
	Delivered = "delivered"
	Retry     = "retry"
	Unknown   = "unknown"
	Failed    = "failed"
	Revoked   = "revoked"
)

type Outcome struct {
	MessageID  int64
	State      string
	Code       string
	RetryAfter time.Duration
}

type Store interface {
	Claim(context.Context) (Job, bool, error)
	// BeginSend validates the original live binding against the claim and commits
	// an in-flight tombstone. Rejection fences stale leases before the HTTP call.
	BeginSend(context.Context, Job, int64) (bool, error)
	Finish(context.Context, Job, Outcome) error
}
type ResolveFunc func(context.Context, Identity) (Route, Token, error)

type Worker struct {
	Store     Store
	Resolve   ResolveFunc
	Transport *Transport
}

// Once processes at most one immutable intent. Payment callbacks are unrelated.
// A durable 'sending' state cannot be reclaimed for another automatic POST.
func (w Worker) Once(ctx context.Context) (bool, error) {
	if w.Store == nil || w.Transport == nil || w.Resolve == nil {
		return false, ErrConfig
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	j, ok, err := w.Store.Claim(ctx)
	if err != nil {
		return false, ErrStore
	}
	if !ok {
		return false, nil
	}
	finish := func(finalCtx context.Context, out Outcome) (bool, error) {
		if out.State == Retry && j.Attempt >= MaxAttempts {
			if out.Code == "rate_limited" {
				out.State = Failed
				out.Code = "rate_limit_exhausted"
			} else {
				out = Outcome{State: Failed, Code: "budget_exhausted"}
			}
		}
		if err := w.Store.Finish(finalCtx, j, out); err != nil {
			return true, ErrStore
		}
		return true, nil
	}
	r, t, err := w.Resolve(ctx, j.Identity)
	if errors.Is(err, ErrRevoked) {
		return finish(ctx, Outcome{State: Revoked, Code: "route_revoked"})
	}
	if err != nil {
		return finish(ctx, Outcome{State: Retry, Code: "config_unavailable", RetryAfter: time.Minute})
	}
	if r.Identity != j.Identity || !validRoute(r) || !t.matches(r.BotID) {
		return finish(ctx, Outcome{State: Failed, Code: "binding_invalid"})
	}
	plain, ok := render(j.Event, r)
	if !ok {
		return finish(ctx, Outcome{State: Failed, Code: "event_invalid"})
	}
	if err := ctx.Err(); err != nil {
		// This job is still only leased. Leave normal lease recovery in
		// charge rather than turning shutdown into a new sending attempt.
		return true, err
	}
	started, err := w.Store.BeginSend(ctx, j, r.BotID)
	if err != nil {
		return true, ErrStore
	}
	if !started {
		return true, nil
	}
	wire, admit, observeFinal, endWire := deliveryWireContext(ctx)
	out := w.Transport.sendAdmitted(wire, r, t, plain, admit, observeFinal)
	endWire()
	// Only a validated provider ACK can produce Delivered. Give the fenced
	// receipt + bot gate transaction its existing bounded window, and never
	// retry a lost COMMIT or convert ambiguous transport into a retry.
	finalCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return finish(finalCtx, out)
}

var (
	orderRef = regexp.MustCompile("^HX-[0-9a-f]{32}$")
	eventRef = regexp.MustCompile("^EV-[0-9a-f]{32}$")
	positive = regexp.MustCompile("^[1-9][0-9]{0,77}$")
)

func validRoute(r Route) bool {
	const limit = 1 << 52
	return r.ProjectID != "" && r.DestinationID != "" && r.Revision > 0 && r.ChatID != 0 && r.ChatID > -limit && r.ChatID < limit && r.ThreadID >= 0 && r.ThreadID <= 1<<31-1 && r.BotID > 0 && r.CredentialGeneration > 0 && (r.BotMode == "global" || r.BotMode == "project") && (r.Locale == "ru" || r.Locale == "en" || r.Locale == "zh-CN")
}

type asset struct {
	name, chain string
	decimals    int
}

var assets = map[string]asset{
	"usdt.bep20": {"USDT", "BNB Smart Chain", 18}, "usdc.bep20": {"USDC", "BNB Smart Chain", 18}, "bsc.bnb": {"BNB", "BNB Smart Chain", 18},
	"usdt.ton": {"USDT", "TON", 6}, "ton.gram": {"GRAM", "TON", 9},
	"usdt.trc20": {"USDT", "TRON", 6}, "tron.trx": {"TRX", "TRON", 6},
	"usdt.erc20": {"USDT", "Ethereum", 6}, "usdc.erc20": {"USDC", "Ethereum", 6}, "ethereum.eth": {"ETH", "Ethereum", 18},
	"bitcoin.btc": {"BTC", "Bitcoin", 8}, "litecoin.ltc": {"LTC", "Litecoin", 8},
}

type notificationCopy struct {
	invoice, payment, due, confirmed, network, order, time, event string
}

var notificationLocales = map[string]notificationCopy{
	"en": {
		invoice: "Invoice created", payment: "Payment confirmed", due: "Amount due", confirmed: "Confirmed amount",
		network: "Network", order: "Order", time: "Time", event: "Event",
	},
	"ru": {
		invoice: "Счёт создан", payment: "Оплата подтверждена", due: "К оплате", confirmed: "Подтверждённая сумма",
		network: "Сеть", order: "Заказ", time: "Время", event: "Событие",
	},
	"zh-CN": {
		invoice: "账单已创建", payment: "付款已确认", due: "应付金额", confirmed: "已确认金额",
		network: "网络", order: "订单", time: "时间", event: "事件",
	},
}

func render(e Event, r Route) (string, bool) {
	a, ok := assets[e.Method]
	copy, localized := notificationLocales[r.Locale]
	if !ok || !localized || !orderRef.MatchString(e.OrderRef) || !eventRef.MatchString(e.EventRef) ||
		!positive.MatchString(e.AmountRaw) || e.OccurredAt.IsZero() {
		return "", false
	}
	if e.Method == "bitcoin.btc" || e.Method == "litecoin.ltc" {
		units, err := strconv.ParseUint(e.AmountRaw, 10, 64)
		if err != nil || units > 8_400_000_000_000_000 || (e.Method == "bitcoin.btc" && units > 2_100_000_000_000_000) {
			return "", false
		}
	}
	var title, amountLabel string
	switch r.Kind {
	case "invoice.created":
		title, amountLabel = "🧾 "+copy.invoice, copy.due
	case "payment.confirmed":
		title, amountLabel = "✅ "+copy.payment, copy.confirmed
	default:
		return "", false
	}
	n := e.AmountRaw
	if len(n) <= a.decimals {
		n = strings.Repeat("0", a.decimals-len(n)+1) + n
	}
	cut := len(n) - a.decimals
	amount := strings.TrimRight(strings.TrimRight(n[:cut]+"."+n[cut:], "0"), ".")
	when := e.OccurredAt.UTC().Format("2006-01-02 15:04:05.999999999 UTC")
	return strings.Join([]string{
		title,
		"",
		notificationField(r.Locale, amountLabel, amount+" "+a.name),
		notificationField(r.Locale, copy.network, a.chain),
		notificationField(r.Locale, copy.order, e.OrderRef),
		notificationField(r.Locale, copy.time, when),
		notificationField(r.Locale, copy.event, e.EventRef),
	}, "\n"), true
}

func notificationField(locale, label, value string) string {
	if locale == "zh-CN" {
		return label + "：" + value
	}
	return label + ": " + value
}
