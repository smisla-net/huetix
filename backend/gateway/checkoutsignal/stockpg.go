package checkoutsignal

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/checkoutsignal/transportbudget"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
	"github.com/smisla-net/huetix/backend/paymentcontract"
	"github.com/shopspring/decimal"
)

//go:embed stockpg_v1.sql
var stockCheckoutStorageSQL string

const (
	stockScopeCacheTTL = 10 * time.Second
	stockCapacity      = 128
	stockQueryLimit    = 120 * time.Millisecond
)

var stockRecipient = regexp.MustCompile(`^0x[0-9a-f]{40}$`)
var stockDecimal = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.[0-9]+)?$`)
var errStockCheckoutObservation = errors.New("checkout observation unavailable")

// ApplyStockCheckoutStorageV1 is an explicit setup-only operation. It must
// never be called by ordinary startup, a payment transaction or a request.
// The separately authorized setup owns the isolated role and DB grants.
func ApplyStockCheckoutStorageV1(ctx context.Context, tx *sql.Tx, project string) error {
	if tx == nil || !storedPolicyProject.MatchString(project) {
		return errStockCheckoutObservation
	}
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO pg_catalog"); err != nil {
		return errStockCheckoutObservation
	}
	if _, err := tx.ExecContext(ctx, stockCheckoutStorageSQL); err != nil {
		return errStockCheckoutObservation
	}
	n, err := tx.ExecContext(ctx, `INSERT INTO huetix_checkout_first_v1.scope(project_id,writer_oid,reader_oid)
VALUES($1,'huetix_checkout_first_writer'::pg_catalog.regrole::oid,'huetix_checkout_first_reader'::pg_catalog.regrole::oid)`, project)
	if err != nil {
		return errStockCheckoutObservation
	}
	if rows, err := n.RowsAffected(); err != nil || rows != 1 {
		return errStockCheckoutObservation
	}
	return nil
}

// StockOptions have no environment, startup or public settings binding. A
// caller supplying the component must also qualify the one existing listener
// with private transportbudget tracking. Operator/test policy refresh is
// deliberate; it is never performed by Info or an observation callback.
type StockOptions struct {
	Origin     paymentcontract.TrustedCheckoutOrigin
	Key        [32]byte
	Project    string
	Writer     *sql.DB
	Reader     *sql.DB
	Confirming func(orderstore.Order) bool
}

type currentStockPolicy struct {
	PolicySnapshot
	until time.Time
}

type pendingStockObservation struct {
	invoice Invoice
	// Only the stock watch coordinate necessary to re-check confirming.
	// Not persisted, returned by the API, or logged.
	order orderstore.Order
	until time.Time
}

// Stock is the optional scoped bridge. There is one handler admission slot
// and a finite in-memory map per configured deployment, not per recipient.
type Stock struct {
	origin, project string
	writer, reader  *sql.DB
	confirming      func(orderstore.Order) bool
	permits         *Permits
	handler         *SignalHandler
	policy          atomic.Pointer[currentStockPolicy]
	mu              sync.Mutex
	pending         map[string]pendingStockObservation
}

func NewStock(options StockOptions) (*Stock, error) {
	if options.Writer == nil || options.Reader == nil || options.Writer == options.Reader ||
		options.Confirming == nil || !storedPolicyProject.MatchString(options.Project) {
		return nil, errStockCheckoutObservation
	}
	permits, err := New(options.Origin, options.Key)
	if err != nil {
		return nil, errStockCheckoutObservation
	}
	s := &Stock{origin: options.Origin.Base(), project: options.Project, writer: options.Writer, reader: options.Reader,
		confirming: options.Confirming, permits: permits, pending: make(map[string]pendingStockObservation)}
	s.handler, err = NewSignalHandler(permits, ServerAdmission{Installation: s.installation, Invoice: s.invoice},
		func(w http.ResponseWriter, bound time.Time) error {
			local, ok := w.(stockBoundWriter)
			if !ok {
				return transportbudget.ErrUnavailable
			}
			return transportbudget.KeepAtMost(local.original, bound)
		}, s.record)
	if err != nil {
		return nil, errStockCheckoutObservation
	}
	return s, nil
}

func (s *Stock) MatchesOrigin(origin string) bool {
	return s != nil && s.handler != nil && s.origin == origin
}

// Refresh is called outside the payment/HTTP path by a single designated
// policy poller. Unknown, in-flight or aged snapshots never mint permits.
func (s *Stock) Refresh(parent context.Context) error {
	s.policy.Store(nil)
	ctx, cancel := context.WithTimeout(parent, stockQueryLimit)
	defer cancel()
	tx, err := s.writer.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true})
	if err != nil {
		return errStockCheckoutObservation
	}
	defer tx.Rollback()
	p, err := HoldScopedPolicy(ctx, tx, s.project)
	if err != nil || tx.Commit() != nil || ctx.Err() != nil {
		return errStockCheckoutObservation
	}
	s.policy.Store(&currentStockPolicy{PolicySnapshot: p, until: time.Now().Add(stockScopeCacheTTL)})
	return nil
}

func (s *Stock) active(now time.Time) (*currentStockPolicy, bool) {
	p := s.policy.Load()
	return p, p != nil && now.Before(p.until) && p.Installation.active() && p.Project.active()
}

func (s *Stock) installation(ctx context.Context) (CollectionPolicy, bool) {
	p, ok := s.active(time.Now())
	if !ok || ctx.Err() != nil {
		return CollectionPolicy{}, false
	}
	return p.Installation, true
}

func directHTTP1(r *http.Request) bool {
	return r != nil && r.TLS != nil && r.TLS.HandshakeComplete && r.ProtoMajor == 1 && r.ProtoMinor == 1 &&
		(r.TLS.NegotiatedProtocol == "" || r.TLS.NegotiatedProtocol == "http/1.1")
}

func (s *Stock) getPending(trade string, now time.Time) (pendingStockObservation, bool) {
	if !s.mu.TryLock() {
		return pendingStockObservation{}, false
	}
	p, ok := s.pending[trade]
	s.mu.Unlock()
	if !ok || !now.Before(p.until) {
		return pendingStockObservation{}, false
	}
	return p, true
}

func (s *Stock) invoice(ctx context.Context, trade string) (Invoice, bool) {
	p, ok := s.active(time.Now())
	stored, found := s.getPending(trade, time.Now())
	if !ok || !found || ctx.Err() != nil || p.Installation != stored.invoice.Installation || p.Project != stored.invoice.Project {
		return Invoice{}, false
	}
	out := stored.invoice
	out.Confirming = s.confirming(stored.order)
	return out, ctx.Err() == nil
}

// Permit only augments a validated stock BSC USDT Info response. It never
// fetches policy or orders, changes the HTTP result, or waits for a writer.
func (s *Stock) Permit(r *http.Request, o orderstore.Order) string {
	if !directHTTP1(r) || r.Host != strings.TrimPrefix(s.origin, "https://") || r.Context().Err() != nil || o.ProjectID != s.project || !validTradeID(o.TradeID) ||
		o.TON != nil || o.ChainID != orderstore.ChainID || o.TokenContract != orderstore.TokenContract ||
		o.StartHeight <= 0 || o.AmountPolicy != orderstore.AmountPolicy || o.Status != "waiting" ||
		o.PaymentURL == "" || o.Recipient == "0x0000000000000000000000000000000000000000" || !stockRecipient.MatchString(o.Recipient) || !stockAmounts(o.PayableUSDT, o.PayableRaw, o.PriceUSD) {
		return ""
	}
	now := time.Now()
	p, ok := s.active(now)
	if !ok || now.Before(o.CreatedAt) || !now.Before(o.ExpiresAt) {
		return ""
	}
	invoice := Invoice{TradeID: o.TradeID, Method: paymentcontract.UsdtBep20, ChainID: o.ChainID,
		TokenContract: o.TokenContract, ExpiresAt: o.ExpiresAt, Status: o.Status, TermsReady: true,
		Installation: p.Installation, Project: p.Project}
	permit, issued := s.permits.Issue(invoice, now)
	if !issued || !s.mu.TryLock() {
		return ""
	}
	defer s.mu.Unlock()
	for key, item := range s.pending {
		if !now.Before(item.until) {
			delete(s.pending, key)
		}
	}
	if _, exists := s.pending[o.TradeID]; !exists && len(s.pending) >= stockCapacity {
		return ""
	}
	// Never retain external ID, payment URL, owner metadata or any request
	// data. Permit itself stays in the one no-store response, not the cache.
	s.pending[o.TradeID] = pendingStockObservation{invoice: invoice,
		order: orderstore.Order{TradeID: o.TradeID, Recipient: o.Recipient, PayableRaw: o.PayableRaw,
			ChainID: o.ChainID, TokenContract: o.TokenContract, StartHeight: o.StartHeight,
			CreatedAt: o.CreatedAt, ExpiresAt: o.ExpiresAt, AmountPolicy: o.AmountPolicy, Status: o.Status},
		until: minTime(o.ExpiresAt, now.Add(permitTTL))}
	return permit
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func stockAmounts(amount, raw, price string) bool {
	for _, v := range []string{amount, raw, price} {
		if len(v) == 0 || len(v) > 80 || !stockDecimal.MatchString(v) {
			return false
		}
	}
	a, ea := decimal.NewFromString(amount)
	n, en := decimal.NewFromString(raw)
	p, ep := decimal.NewFromString(price)
	return ea == nil && en == nil && ep == nil && a.IsPositive() && n.IsPositive() && p.IsPositive() &&
		n.Equal(n.Truncate(0)) && a.Shift(18).Equal(n)
}

func (s *Stock) record(ctx context.Context, write FirstWrite) error {
	saved, ok := s.invoice(ctx, write.TradeID)
	if !ok || saved.Confirming || ctx.Err() != nil {
		return errStockCheckoutObservation
	}
	// The database function takes the actual current scoped policy/epoch
	// gates, rechecks the real invoice, then writes at most its one first row.
	var observed bool
	err := s.writer.QueryRowContext(ctx, `SELECT huetix_checkout_first_v1.record_first($1,$2,$3,$4)`,
		write.TradeID, write.InstallationEpoch, write.ProjectEpoch, write.ExpiresAt).Scan(&observed)
	if err != nil {
		return errStockCheckoutObservation
	}
	return nil
}

// Observed is optional and never turns missing scope, OFF or no rows into
// a numerical zero. It is a separate cutoff-bounded observed lower bound,
// not an assertion of snapshot coverage or a percentage.
func (s *Stock) Observed(parent context.Context, project string, from, to, asOf time.Time) *int64 {
	if project != s.project {
		return nil
	}
	if _, ok := s.active(time.Now()); !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, stockQueryLimit)
	defer cancel()
	var count sql.NullInt64
	if err := s.reader.QueryRowContext(ctx, `SELECT huetix_checkout_first_v1.observed_lower_bound($1,$2,$3,$4)`,
		project, from, to, asOf).Scan(&count); err != nil || !count.Valid || count.Int64 <= 0 || ctx.Err() != nil {
		return nil
	}
	return &count.Int64
}

type stockBoundWriter struct {
	http.ResponseWriter
	original *http.Request
}

// Serve takes only the exact optional same-origin signal path. The ordinary
// app handles everything else, unchanged, including the OFF case and H2.
// Dedicated route response close prevents net/http's post-handler unread
// HTTP/1 body drain from becoming another unbounded observer operation.
func (s *Stock) Serve(w http.ResponseWriter, r *http.Request) bool {
	if s == nil || s.handler == nil || !directHTTP1(r) || r.URL == nil || r.URL.Path != SignalPath ||
		r.Method != http.MethodPost || r.RequestURI != SignalPath || r.Host != strings.TrimPrefix(s.origin, "https://") {
		return false
	}
	w.Header().Set("Connection", "close")
	if len(r.Header.Values("Expect")) != 0 {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	s.handler.ServeHTTP(stockBoundWriter{w, r}, r)
	return true
}
