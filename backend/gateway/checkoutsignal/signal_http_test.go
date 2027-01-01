package checkoutsignal

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type signalFixtureKey struct{}

type signalRecorder struct {
	*httptest.ResponseRecorder
	transportDeadline time.Time
	ceiling           time.Time
	deadline          time.Time
	budgetAttempts    int
	budgetErr         error
	onBudget          func()
}

// This is an explicit synthetic serving-layer contract spy, not a transport.
// In particular the recorder implements no SetReadDeadline method.
func fixtureBodyBudget(out http.ResponseWriter, ceiling time.Time) error {
	w, ok := out.(*signalRecorder)
	if !ok {
		return errors.New("synthetic transport unavailable")
	}
	w.budgetAttempts++
	now := time.Now()
	if !w.transportDeadline.After(now) || !ceiling.After(now) {
		return errors.New("synthetic deadline unknown or expired")
	}
	if w.budgetErr != nil {
		return w.budgetErr
	}
	w.ceiling = ceiling
	w.deadline = w.transportDeadline
	if ceiling.Before(w.deadline) {
		w.deadline = ceiling
	}
	if w.onBudget != nil {
		w.onBudget()
	}
	return nil
}

func knownSignalRecorder() *signalRecorder {
	return &signalRecorder{
		ResponseRecorder:  httptest.NewRecorder(),
		transportDeadline: time.Now().Add(time.Second),
	}
}

type signalCountedBody struct {
	io.Reader
	count int
	reads int
}

func (b *signalCountedBody) Read(p []byte) (int, error) {
	b.reads++
	n, err := b.Reader.Read(p)
	b.count += n
	return n, err
}
func (*signalCountedBody) Close() error { return nil }

func prototypeBody(trade, permit string) string {
	return `{"trade_id":"` + trade + `","permit":"` + permit + `"}`
}

func prototypeRequest(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, SignalPath, strings.NewReader(body))
	r.Host = "checkout.example"
	r.TLS = &tls.ConnectionState{} // synthetic; no network or TLS handshake
	r.Header.Set("Origin", testOrigin)
	r.Header.Set("Content-Type", "application/json")
	return r
}

func neutralSignal(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusNoContent || w.Body.Len() != 0 ||
		w.Header().Get("Cache-Control") != "no-store" ||
		w.Header().Get("Referrer-Policy") != "no-referrer" ||
		w.Header().Get("X-Content-Type-Options") != "nosniff" || len(w.Header()) != 3 {
		t.Fatal("prototype response revealed more than the fixed neutral result")
	}
}

func TestSignalHandlerPrototype(t *testing.T) {
	now := fixtureClock()
	p := makePermits(t, testOrigin, goldenKey())
	invoice := fixtureInvoice(now)
	baseline := invoice
	permit, ok := p.Issue(invoice, now)
	if !ok {
		t.Fatal("positive synthetic permit missing")
	}
	body := prototypeBody(testTrade, permit)
	var calls [3]int
	var captured FirstWrite
	var capturedDeadline time.Time
	var installMissing, invoiceMissing bool
	var firstErr error
	var receivedRequestValue bool
	source := ServerAdmission{
		Installation: func(ctx context.Context) (CollectionPolicy, bool) {
			calls[0]++
			receivedRequestValue = receivedRequestValue || ctx.Value(signalFixtureKey{}) != nil
			return invoice.Installation, !installMissing
		},
		Invoice: func(ctx context.Context, trade string) (Invoice, bool) {
			calls[1]++
			receivedRequestValue = receivedRequestValue || ctx.Value(signalFixtureKey{}) != nil
			return invoice, !invoiceMissing
		},
	}
	adapter := func(ctx context.Context, write FirstWrite) error {
		calls[2]++
		receivedRequestValue = receivedRequestValue || ctx.Value(signalFixtureKey{}) != nil
		captured = write
		capturedDeadline, _ = ctx.Deadline()
		return firstErr
	}
	if invalid, err := NewSignalHandler(p, source, nil, adapter); invalid != nil || !errors.Is(err, errSignalHandler) {
		t.Fatal("prototype constructed without a serving-layer body budget")
	}
	h, err := NewSignalHandler(p, source, fixtureBodyBudget, adapter)
	if err != nil || h == nil {
		t.Fatal("could not construct prototype")
	}
	h.clock = fixtureClock

	do := func(r *http.Request) *signalRecorder {
		t.Helper()
		w := knownSignalRecorder()
		h.ServeHTTP(w, r)
		neutralSignal(t, w.ResponseRecorder)
		return w
	}
	for name, mutate := range map[string]func(*http.Request){
		"method":                func(r *http.Request) { r.Method = http.MethodGet },
		"host":                  func(r *http.Request) { r.Host = "different.example" },
		"host with port":        func(r *http.Request) { r.Host = "checkout.example:443" },
		"wrong origin":          func(r *http.Request) { r.Header.Set("Origin", "https://different.example") },
		"missing origin":        func(r *http.Request) { r.Header.Del("Origin") },
		"dual origin":           func(r *http.Request) { r.Header.Add("Origin", testOrigin) },
		"case duplicate origin": func(r *http.Request) { r.Header["origin"] = []string{testOrigin} },
		"combined origin":       func(r *http.Request) { r.Header.Set("Origin", testOrigin+", "+testOrigin) },
		"path":                  func(r *http.Request) { r.URL.Path = "/api/v1/pay/info" },
		"request target":        func(r *http.Request) { r.RequestURI = "https://checkout.example" + SignalPath },
		"query":                 func(r *http.Request) { r.URL.RawQuery = "synthetic=yes" },
		"trailing question":     func(r *http.Request) { r.RequestURI += "?" },
		"escape":                func(r *http.Request) { r.URL.RawPath = "/api/v1/pay/%63heckout-ready" },
		"forwarded TLS only": func(r *http.Request) {
			r.TLS = nil
			r.Header.Set("X-Forwarded-Proto", "https")
		},
		"wrong media":    func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
		"dual media":     func(r *http.Request) { r.Header.Add("Content-Type", "application/json") },
		"cookie":         func(r *http.Request) { r.Header.Set("Cookie", "fixture=ignored") },
		"bearer":         func(r *http.Request) { r.Header.Set("Authorization", "Bearer synthetic") },
		"content coding": func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") },
		"trailer":        func(r *http.Request) { r.Trailer = http.Header{"Origin": []string{testOrigin}} },
		"chunked":        func(r *http.Request) { r.TransferEncoding = []string{"chunked"} },
		"unknown length": func(r *http.Request) { r.ContentLength = -1 },
		"large length":   func(r *http.Request) { r.ContentLength = maxSignalBody + 1 },
	} {
		r := prototypeRequest(body)
		spy := &signalCountedBody{Reader: strings.NewReader(body)}
		r.Body = spy
		mutate(r)
		if w := do(r); spy.reads != 0 || w.budgetAttempts != 0 || calls != ([3]int{}) {
			t.Fatalf("ineligible protocol reached body or admission: %s", name)
		}
	}

	for name, malformed := range map[string]string{
		"array":            "[" + body + "]",
		"outer null":       "null",
		"missing permit":   `{"trade_id":"` + testTrade + `"}`,
		"missing trade":    `{"permit":"` + permit + `"}`,
		"extra field":      body[:len(body)-1] + `,"project_id":"synthetic"}`,
		"duplicate trade":  body[:len(body)-1] + `,"trade_id":"` + testTrade + `"}`,
		"duplicate permit": body[:len(body)-1] + `,"\u0070ermit":"` + permit + `"}`,
		"wrong field case": strings.Replace(body, "trade_id", "Trade_ID", 1),
		"empty value":      prototypeBody("", permit),
		"bad trade format": prototypeBody(testTrade+"/", permit),
		"legacy permit":    prototypeBody(testTrade, testLegacyPermit),
		"nonstring permit": `{"trade_id":"` + testTrade + `","permit":null}`,
		"nested value":     `{"trade_id":"` + testTrade + `","permit":[]}`,
		"second JSON":      body + "{}",
		"raw suffix":       body + "junk",
	} {
		do(prototypeRequest(malformed))
		if calls != ([3]int{}) {
			t.Fatalf("malformed body reached admission: %s", name)
		}
	}
	spy := &signalCountedBody{Reader: strings.NewReader(strings.Repeat("X", maxSignalBody*4))}
	r := prototypeRequest(body)
	r.Body = spy
	do(r)
	if spy.count != maxSignalBody+1 || calls != ([3]int{}) {
		t.Fatal("oversized streaming read was not capped")
	}
	r = prototypeRequest(body)
	r.ContentLength--
	do(r)
	if calls != ([3]int{}) {
		t.Fatal("mismatched declared length reached admission")
	}
	assertNoRead := func(ctx context.Context, out http.ResponseWriter, record *httptest.ResponseRecorder) {
		t.Helper()
		r := prototypeRequest(body).WithContext(ctx)
		unread := &signalCountedBody{Reader: strings.NewReader(body)}
		r.Body = unread
		h.ServeHTTP(out, r)
		neutralSignal(t, record)
		if unread.reads != 0 || calls != ([3]int{}) {
			t.Fatal("refused body budget reached body or admission")
		}
	}
	unqualified := httptest.NewRecorder()
	assertNoRead(context.Background(), unqualified, unqualified)
	for _, reject := range []*signalRecorder{
		{ResponseRecorder: httptest.NewRecorder()},
		{ResponseRecorder: httptest.NewRecorder(), transportDeadline: time.Now().Add(-time.Second)},
		{ResponseRecorder: httptest.NewRecorder(), transportDeadline: time.Now().Add(time.Second),
			budgetErr: errors.New("synthetic enforcement failed")},
	} {
		assertNoRead(context.Background(), reject, reject.ResponseRecorder)
		if reject.budgetAttempts != 1 || !reject.deadline.IsZero() {
			t.Fatal("refused body budget installed a synthetic deadline")
		}
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	cancelRecorder := knownSignalRecorder()
	assertNoRead(canceled, cancelRecorder, cancelRecorder.ResponseRecorder)
	if cancelRecorder.budgetAttempts != 0 {
		t.Fatal("already canceled request reached the body budget")
	}
	duringBudget, cancelDuringBudget := context.WithCancel(context.Background())
	defer cancelDuringBudget()
	budgetRecorder := knownSignalRecorder()
	budgetRecorder.onBudget = cancelDuringBudget
	assertNoRead(duringBudget, budgetRecorder, budgetRecorder.ResponseRecorder)
	if budgetRecorder.budgetAttempts != 1 || budgetRecorder.deadline.IsZero() {
		t.Fatal("cancellation witness did not enter and complete the body budget spy")
	}

	other := "Ab0123456789CdEfG2"
	foreign, ok := makePermits(t, "https://different.example", goldenKey()).Issue(baseline, now)
	if !ok {
		t.Fatal("foreign origin fixture could not issue")
	}
	for _, unrelated := range []string{
		prototypeBody(other, permit),
		prototypeBody(testTrade, permit[:65]+"Q"),
		prototypeBody(testTrade, foreign),
	} {
		calls = [3]int{}
		do(prototypeRequest(unrelated))
		if calls != ([3]int{1, 0, 0}) {
			t.Fatal("invalid MAC reached the invoice lookup or durable adapter")
		}
	}
	for name, change := range map[string]func(){
		"installation unavailable": func() { installMissing = true },
		"installation OFF":         func() { invoice.Installation.Enabled = false },
		"installation changed":     func() { invoice.Installation.Epoch += 2 },
		"invoice unavailable":      func() { invoiceMissing = true },
		"project OFF":              func() { invoice.Project.Enabled = false },
		"project changed":          func() { invoice.Project.Epoch += 2 },
		"wrong saved trade":        func() { invoice.TradeID = other },
		"wrong saved asset":        func() { invoice.ChainID = 1 },
		"expired":                  func() { invoice.ExpiresAt = now },
		"cancelled":                func() { invoice.Status = "cancelled" },
		"confirming":               func() { invoice.Confirming = true },
	} {
		invoice, calls, installMissing, invoiceMissing = baseline, [3]int{}, false, false
		change()
		do(prototypeRequest(body))
		wantLookup := 1
		if strings.HasPrefix(name, "installation") {
			wantLookup = 0
		}
		if calls != ([3]int{1, wantLookup, 0}) {
			t.Fatalf("ineligible server scope reached durable adapter or did excess work: %s", name)
		}
	}
	invoice, installMissing, invoiceMissing = baseline, false, false
	for _, outcome := range []error{nil, errors.New("synthetic unknown commit")} {
		firstErr, calls = outcome, [3]int{}
		before := time.Now()
		supplied := context.WithValue(context.Background(), signalFixtureKey{}, "synthetic-middleware-metadata")
		w := do(prototypeRequest(body + " \t\n").WithContext(supplied))
		after := time.Now()
		if calls != ([3]int{1, 1, 1}) || receivedRequestValue || captured.TradeID != testTrade ||
			captured.ProjectEpoch != baseline.Project.Epoch || captured.InstallationEpoch != baseline.Installation.Epoch ||
			!captured.ExpiresAt.Equal(now.Add(time.Minute)) ||
			w.budgetAttempts != 1 || !w.ceiling.Equal(capturedDeadline) || !w.deadline.Equal(w.ceiling) ||
			capturedDeadline.Before(before.Add(signalBudget)) ||
			capturedDeadline.After(after.Add(signalBudget)) {
			t.Fatal("v2 scope, bounded context or one-attempt adapter handoff changed")
		}
		// Same fixture receipt again intentionally invokes the adapter once.
		// No prototype ownership check or acknowledgement means dedup.
		do(prototypeRequest(body))
		if calls != ([3]int{2, 2, 2}) {
			t.Fatal("prototype retried an operation or unexpectedly deduped")
		}
	}

	// A wider parent gets the configured cap above, an earlier one wins.
	short, stop := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer stop()
	parentEnd, _ := short.Deadline()
	calls = [3]int{}
	shortRecorder := do(prototypeRequest(body).WithContext(short))
	if calls != ([3]int{1, 1, 1}) || !capturedDeadline.Equal(parentEnd) ||
		!shortRecorder.ceiling.Equal(parentEnd) || !shortRecorder.deadline.Equal(parentEnd) {
		t.Fatal("caller deadline was extended or not propagated")
	}

	// With no earlier caller context, this known transport-only bound
	// is still preserved by the spy. No socket or slow request is used.
	calls = [3]int{}
	earlierTransport := &signalRecorder{
		ResponseRecorder:  httptest.NewRecorder(),
		transportDeadline: time.Now().Add(220 * time.Millisecond),
	}
	h.ServeHTTP(earlierTransport, prototypeRequest(body))
	neutralSignal(t, earlierTransport.ResponseRecorder)
	if calls != ([3]int{1, 1, 1}) || earlierTransport.budgetAttempts != 1 ||
		!earlierTransport.ceiling.After(earlierTransport.transportDeadline) ||
		!earlierTransport.deadline.Equal(earlierTransport.transportDeadline) ||
		!earlierTransport.ceiling.Equal(capturedDeadline) {
		t.Fatal("known earlier transport budget was widened or synthetic control was vacuous")
	}

	// Use a controlled fixture barrier instead of racing the wall-clock
	// deadline. The second request must drop even if a misbehaving adapter
	// fails to return on time. The test always releases its own goroutine.
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	finish := func() { releaseOnce.Do(func() { close(release) }) }
	defer finish()
	done := make(chan *httptest.ResponseRecorder, 1)
	h.write = func(ctx context.Context, data FirstWrite) error {
		started <- struct{}{}
		<-release
		return ctx.Err()
	}
	go func() {
		w := knownSignalRecorder()
		h.ServeHTTP(w, prototypeRequest(body))
		done <- w.ResponseRecorder
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first writer was not entered")
	}
	before := calls
	w := do(prototypeRequest(body))
	if calls != before || w.budgetAttempts != 0 {
		t.Fatal("busy prototype waited for or entered admission")
	}
	finish()
	select {
	case result := <-done:
		neutralSignal(t, result)
	case <-time.After(2 * time.Second):
		t.Fatal("could not join held fixture writer")
	}

	attempts := 0
	var observedErr error
	h.write = func(ctx context.Context, data FirstWrite) error {
		attempts++
		<-ctx.Done()
		observedErr = ctx.Err()
		return observedErr
	}
	do(prototypeRequest(body))
	if attempts != 1 || !errors.Is(observedErr, context.DeadlineExceeded) {
		t.Fatal("cooperative adapter deadline or no-retry policy changed")
	}
	t.Log("CHECKOUT_SIGNAL_HTTP_PROTOTYPE: fixed neutral response, invalid scope refused, one bounded handoff")
}
