package transportbudget

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fixtureConn struct {
	net.Conn
	failRead, failBoth   bool
	readCalls, bothCalls int
}

var errFixture = errors.New("synthetic setter failure")

func (c *fixtureConn) SetReadDeadline(t time.Time) error {
	c.readCalls++
	if c.failRead {
		return errFixture
	}
	return c.Conn.SetReadDeadline(t)
}
func (c *fixtureConn) SetDeadline(t time.Time) error {
	c.bothCalls++
	if c.failBoth {
		return errFixture
	}
	return c.Conn.SetDeadline(t)
}

func TestTrackedReadDeadlineState(t *testing.T) {
	conn, other := net.Pipe()
	defer other.Close()
	raw := &fixtureConn{Conn: conn}
	c := &trackedConn{Conn: raw}
	defer c.Close()
	r := httptest.NewRequest(http.MethodPost, "https://checkout.example/fixture", strings.NewReader("x"))
	r.TLS = &tls.ConnectionState{HandshakeComplete: true, NegotiatedProtocol: "http/1.1"}
	r = r.WithContext(ConnContext(nil)(r.Context(), tls.Server(c, &tls.Config{})))
	now := time.Now()
	near, lower, later := now.Add(5*time.Second), now.Add(3*time.Second), now.Add(8*time.Second)
	refused := func(req *http.Request, end time.Time) {
		t.Helper()
		if err := KeepAtMost(req, end); !errors.Is(err, ErrUnavailable) {
			t.Fatal("unavailable bound accepted")
		}
	}
	refused(r, later) // no setter at accept, not authorization to invent one
	if raw.readCalls != 0 || raw.bothCalls != 0 {
		t.Fatal("unknown state invoked a socket setter")
	}
	if err := c.SetDeadline(near); err != nil {
		t.Fatal("fixture combined deadline not installed")
	}
	if err := KeepAtMost(r, later); err != nil || !c.readUntil.Equal(near) || raw.readCalls != 0 {
		t.Fatal("earlier combined socket deadline was changed")
	}
	if err := KeepAtMost(r, lower); err != nil || !c.readUntil.Equal(lower) || raw.readCalls != 1 {
		t.Fatal("known read deadline was not clamped once")
	}
	if err := c.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal("fixture read deadline clear failed")
	}
	refused(r, later)
	if err := c.SetReadDeadline(now.Add(-time.Second)); err != nil {
		t.Fatal("fixture expired read deadline setup failed")
	}
	refused(r, later)
	if raw.readCalls != 3 {
		t.Fatal("clear or expired state was rearmed")
	}
	if err := c.SetReadDeadline(near); err != nil {
		t.Fatal("fixture read deadline reset failed")
	}
	raw.failRead = true
	refused(r, lower)
	if raw.readCalls != 5 || !c.readUntil.IsZero() {
		t.Fatal("failed clamp did not invalidate the transport state")
	}
	raw.failRead = false
	refused(r, later)
	if raw.readCalls != 5 {
		t.Fatal("unknown state retried the failed setter")
	}
	if err := c.SetReadDeadline(near); err != nil {
		t.Fatal("fixture known bound not recovered")
	}
	raw.failRead = true
	if err := c.SetReadDeadline(lower); !errors.Is(err, errFixture) || !c.readUntil.IsZero() {
		t.Fatal("ordinary read setter failure not preserved")
	}
	raw.failRead = false
	refused(r, later)
	if err := c.SetReadDeadline(near); err != nil {
		t.Fatal("fixture second known bound not recovered")
	}
	raw.failBoth = true
	if err := c.SetDeadline(lower); !errors.Is(err, errFixture) || !c.readUntil.IsZero() {
		t.Fatal("ordinary combined setter failure not preserved")
	}
	raw.failBoth = false
	refused(r, later)
	if err := c.SetDeadline(near); err != nil {
		t.Fatal("fixture combined bound not recovered")
	}

	canceled, cancel := context.WithCancel(r.Context())
	cancel()
	refused(r.WithContext(canceled), lower)
	refused(r, time.Time{})
	refused(nil, lower)
	plain := r.Clone(r.Context())
	plain.TLS = nil
	plain.Header.Set("X-Forwarded-Proto", "https")
	refused(plain, lower)
	h2 := r.Clone(r.Context())
	h2.ProtoMajor, h2.ProtoMinor = 2, 0
	refused(h2, lower)
	wrongALPN := r.Clone(r.Context())
	wrongALPN.TLS = &tls.ConnectionState{HandshakeComplete: true, NegotiatedProtocol: "h2"}
	refused(wrongALPN, lower)
	unbound := r.WithContext(ConnContext(nil)(context.Background(), c))
	refused(unbound, lower)
	foreign := tls.Server(other, &tls.Config{})
	refused(r.WithContext(ConnContext(nil)(context.Background(), foreign)), lower)
	type retainedContextValue struct{}
	inherited := context.WithValue(r.Context(), retainedContextValue{}, true)
	refused(r.WithContext(ConnContext(nil)(inherited, foreign)), lower)
	refused(r.WithContext(ConnContext(nil)(inherited, c)), lower)
	previous := ConnContext(func(context.Context, net.Conn) context.Context { return inherited })
	masked := previous(context.Background(), foreign)
	if masked.Value(retainedContextValue{}) != true {
		t.Fatal("composition lost unrelated context values")
	}
	refused(r.WithContext(masked), lower)
	replacement := &trackedConn{Conn: other}
	current := previous(context.Background(), tls.Server(replacement, &tls.Config{}))
	if current.Value(connKey{}) != replacement {
		t.Fatal("matching attachment did not replace the inherited connection")
	}
	refused(r.WithContext(current), lower) // new connection has no installed deadline
	if !c.readUntil.Equal(near) || raw.bothCalls != 3 || raw.readCalls != 8 {
		t.Fatal("ineligible request touched an existing deadline")
	}
	strict, stop := context.WithDeadline(r.Context(), lower)
	defer stop()
	if err := KeepAtMost(r.WithContext(strict), later); err != nil || !c.readUntil.Equal(lower) || raw.readCalls != 9 {
		t.Fatal("earlier live request context did not also bound the socket")
	}
	if err := c.Close(); err != nil {
		t.Fatal("fixture socket close failed")
	}
	refused(r, lower)
	if !errors.Is(c.SetDeadline(lower), net.ErrClosed) ||
		!errors.Is(c.SetReadDeadline(lower), net.ErrClosed) ||
		raw.bothCalls != 3 || raw.readCalls != 9 || !c.readUntil.IsZero() {
		t.Fatal("closed socket state was reused")
	}
}

type waitingCloseConn struct {
	net.Conn
	entered chan struct{}
	release chan struct{}
}

func (c *waitingCloseConn) Close() error {
	close(c.entered)
	<-c.release
	return c.Conn.Close()
}

func TestBudgetInvalidatedBeforeUnderlyingCloseReturns(t *testing.T) {
	raw, peer := net.Pipe()
	defer peer.Close()
	under := &waitingCloseConn{Conn: raw, entered: make(chan struct{}), release: make(chan struct{})}
	c := &trackedConn{Conn: under}
	now := time.Now()
	if err := c.SetReadDeadline(now.Add(3 * time.Second)); err != nil {
		t.Fatal("fixture read deadline not installed")
	}
	r := httptest.NewRequest(http.MethodPost, "https://checkout.example/fixture", strings.NewReader("x"))
	r.TLS = &tls.ConnectionState{HandshakeComplete: true, NegotiatedProtocol: "http/1.1"}
	r = r.WithContext(ConnContext(nil)(r.Context(), tls.Server(c, &tls.Config{})))
	closed := make(chan error, 1)
	go func() { closed <- c.Close() }()
	defer func() {
		close(under.release)
		select {
		case err := <-closed:
			if err != nil {
				t.Error("fixture underlying close failed")
			}
		case <-time.After(2 * time.Second):
			t.Error("fixture underlying close did not join")
		}
	}()
	select {
	case <-under.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("outer close did not enter underlying transport")
	}
	result := make(chan error, 1)
	go func() { result <- KeepAtMost(r, now.Add(time.Second)) }()
	select {
	case err := <-result:
		if !errors.Is(err, ErrUnavailable) {
			t.Fatal("closing socket could be clamped")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("closing socket kept its state mutex across transport close")
	}
}

func TestBudgetAttachesToDirectHTTP1TLS(t *testing.T) {
	type previousKey struct{}
	done := make(chan bool, 1)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Value(previousKey{}) != true {
			done <- false
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		attached, _ := r.Context().Value(connKey{}).(*trackedConn)
		if attached == nil {
			done <- false
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		attached.mu.Lock()
		before := attached.readUntil
		attached.mu.Unlock()
		ceiling := time.Now().Add(750 * time.Millisecond)
		err := KeepAtMost(r, ceiling)
		attached.mu.Lock()
		actual := attached.readUntil
		attached.mu.Unlock()
		n, bodyErr := io.Copy(io.Discard, io.LimitReader(r.Body, 2))
		done <- err == nil && before.After(ceiling) && actual.Equal(ceiling) && bodyErr == nil && n == 1
		w.WriteHeader(http.StatusNoContent)
	}))
	addr, ok := s.Listener.Addr().(*net.TCPAddr)
	if !ok || !addr.IP.IsLoopback() {
		s.Close()
		t.Fatal("fixture listener not loopback")
	}
	s.Listener = WrapListener(s.Listener)
	if WrapListener(s.Listener) != s.Listener || WrapListener(nil) != nil {
		s.Close()
		t.Fatal("listener wrapper ownership changed")
	}
	s.EnableHTTP2 = false
	s.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
	s.Config.ReadHeaderTimeout = time.Second
	s.Config.ReadTimeout = 2 * time.Second
	s.Config.WriteTimeout = 2 * time.Second
	s.Config.ConnContext = ConnContext(func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, previousKey{}, true)
	})
	s.StartTLS()
	t.Cleanup(func() {
		s.CloseClientConnections()
		s.Close()
	})
	tr := s.Client().Transport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DialTLSContext, tr.DialTLS = nil, nil
	tr.DisableKeepAlives = true
	tr.ForceAttemptHTTP2 = false
	dest := addr.String()
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || address != dest {
			return nil, errFixture
		}
		return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, network, address)
	}
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{
		Timeout: 3 * time.Second, Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequest(http.MethodPost, s.URL, strings.NewReader("x"))
	if err != nil {
		t.Fatal("could not create fixture request")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal("fixture HTTP/1 TLS request failed")
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1))
	_ = resp.Body.Close()
	if readErr != nil || len(body) != 0 || resp.StatusCode != http.StatusNoContent ||
		resp.TLS == nil || resp.ProtoMajor != 1 || resp.ProtoMinor != 1 {
		t.Fatal("unexpected fixture transport or reply")
	}
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("TLS request lacked a previously enforced transport deadline or didn't shorten it")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fixture did not return deadline evidence")
	}
	t.Log("CHECKOUT_BUDGET_TRANSPORT: direct HTTP1 TLS, inherited hook and installed deadline clamped")
}
