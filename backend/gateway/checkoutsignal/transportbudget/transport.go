// Package transportbudget provides an uninstalled HTTP/1 TLS read-deadline
// capability. It does not start a server, register routes, or collect data.
package transportbudget

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"
)

// ErrUnavailable intentionally carries no connection or request details.
var ErrUnavailable = errors.New("checkout body budget unavailable")

type listener struct{ net.Listener }

func (l *listener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &trackedConn{Conn: c}, nil
}

// WrapListener can decorate the existing TCP listener before its existing
// Server.ServeTLS call. It does not own another listener, configure TLS or
// change any deadline until the server actually installs one. Keep the
// original listener when the capability is not installed.
func WrapListener(base net.Listener) net.Listener {
	if base == nil {
		return nil
	}
	if _, ok := base.(*listener); ok {
		return base
	}
	return &listener{Listener: base}
}

type trackedConn struct {
	net.Conn
	mu        sync.Mutex
	readUntil time.Time // zero means cleared or unknown, never authorization
	closed    bool
}

// Use this only while holding mu and after observing the underlying setter's
// result. A failed setter makes the effective state uncertain.
func (c *trackedConn) record(t time.Time, err error) error {
	if err != nil {
		c.readUntil = time.Time{}
		return err
	}
	c.readUntil = t
	return nil
}

func (c *trackedConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return net.ErrClosed
	}
	return c.record(t, c.Conn.SetDeadline(t))
}

func (c *trackedConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return net.ErrClosed
	}
	return c.record(t, c.Conn.SetReadDeadline(t))
}

func (c *trackedConn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return net.ErrClosed
	}
	c.closed, c.readUntil = true, time.Time{}
	c.mu.Unlock()
	// Invalidate first. Do not hold the state lock across the underlying Close.
	return c.Conn.Close()
}

type connKey struct{}

// ConnContext composes the existing server hook. Only the exact resulting
// TLS connection over our listener gets private context authority. An
// unwrapped, plain, foreign, or unrecognized connection remains unknown.
func ConnContext(previous func(context.Context, net.Conn) context.Context) func(context.Context, net.Conn) context.Context {
	return func(ctx context.Context, conn net.Conn) context.Context {
		if previous != nil {
			ctx = previous(ctx, conn)
		}
		if ctx == nil {
			return nil // leave the existing net/http hook contract unchanged
		}
		var local *trackedConn
		if session, ok := conn.(*tls.Conn); ok && session != nil {
			local, _ = session.NetConn().(*trackedConn)
		}
		// Always overwrite our private key. A previous hook or the base
		// context may carry an attachment from another connection. A
		// typed nil masks it without dropping unrelated context values.
		return context.WithValue(ctx, connKey{}, local)
	}
}

// KeepAtMost retains an already-known earlier socket read deadline or clamps
// it to ceiling. Use only on the original live request, before any body read,
// from the trusted HTTP/1 backend TLS serving layer. It never installs the
// first known bound, revives an expired one, or trusts headers. It is not an
// HTTP/2 stream implementation or a proxy-hop admission decision.
func KeepAtMost(r *http.Request, ceiling time.Time) error {
	if r == nil || r.TLS == nil || !r.TLS.HandshakeComplete ||
		r.ProtoMajor != 1 || r.ProtoMinor != 1 ||
		(r.TLS.NegotiatedProtocol != "" && r.TLS.NegotiatedProtocol != "http/1.1") {
		return ErrUnavailable
	}
	ctx := r.Context()
	if ctx.Err() != nil {
		return ErrUnavailable
	}
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(ceiling) {
		ceiling = deadline
	}
	c, ok := ctx.Value(connKey{}).(*trackedConn)
	if !ok || c == nil {
		return ErrUnavailable
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if c.closed || ctx.Err() != nil || !c.readUntil.After(now) || !ceiling.After(now) {
		return ErrUnavailable
	}
	if ceiling.Before(c.readUntil) {
		if err := c.record(ceiling, c.Conn.SetReadDeadline(ceiling)); err != nil {
			return ErrUnavailable
		}
	}
	if ctx.Err() != nil || !c.readUntil.After(time.Now()) {
		return ErrUnavailable
	}
	return nil
}
