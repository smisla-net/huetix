package tron

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"
)

// The optional request is already on the wire when financial work arrives.
// A successful optional response can hold that request at the pacer; a 429
// must instead reach the waiter without a financial HTTP start. Neither
// result may let a second optional request overtake the waiting receipt.
func TestTRONReceiptArrivesDuringOptionalResponse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{{"off", 0}, {"empty_ok", 200}, {"retry_after", 429}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			entered, release := make(chan struct{}), make(chan struct{})
			var open sync.Once
			unblock := func() { open.Do(func() { close(release) }) }
			w := newWire()
			w.history = func(rw http.ResponseWriter, r *http.Request) {
				if tc.status == 0 || r.URL.Query().Get("only_unconfirmed") != "true" {
					t.Error("unexpected history request")
					rw.WriteHeader(500)
					return
				}
				select {
				case <-entered:
					t.Error("second optional request reached fixture")
					rw.WriteHeader(500)
					return
				default:
					close(entered)
				}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				if tc.status == 429 {
					rw.Header().Set("Retry-After", "5")
					rw.WriteHeader(429)
					return
				}
				fmt.Fprint(rw, `{"success":true,"data":[],"meta":{"at":1,"page_size":0}}`)
			}
			c := w.start(t)
			defer unblock()
			c.pacer = newRequestPacer(requestSpacing) // restore stock 500 ms (wire fixtures normally omit spacing)
			var firstAt time.Time
			financialStarts := 0
			base := c.http.Transport
			c.http.Transport = pacingRoundTrip(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost { // all financial calls in this cold receipt proof
					if financialStarts == 0 {
						firstAt = time.Now()
					}
					financialStarts++
				}
				return base.RoundTrip(r)
			})

			optional := func() (int, error) { _, n, e := c.PreviewMeasured(ctx, TRX, receiveHex, ms-3000, ms); return n, e }
			type observation struct {
				starts int
				err    error
			}
			optionalResult := make(chan observation, 1)
			if tc.status != 0 {
				go func() {
					n, e := optional()
					optionalResult <- observation{n, e}
				}()
				select {
				case <-entered:
				case <-ctx.Done():
					t.Fatal("no admitted request")
				}
			}
			head := Header{Number: 43, TimeMS: ms, ID: w.head["blockID"].(string)}
			resolve := func() error {
				r, e := c.Resolve(ctx, USDT, receiveHex, txid, head)
				if e != nil {
					return e
				}
				if len(r.Events) != 2 || r.Events[0].Index != 1 || r.Events[1].Index != 2 {
					return errors.New("wrong receiving events")
				}
				for _, v := range r.Events {
					if v.TxID != txid || v.To != receiveHex || v.AmountRaw != "10000" {
						return errors.New("wrong receiving transfer")
					}
				}
				return nil
			}
			arrive := time.Now()
			result := make(chan error, 1)
			go func() { result <- resolve() }()
			var released time.Time
			if tc.status != 0 {
				waitFinancialQueued(t, c.pacer)
				if n, e := optional(); n != 0 || !errors.Is(e, errPreviewDeferred) {
					t.Fatalf("contending optional: starts=%d err=%v", n, e)
				}
				released = time.Now()
				unblock()
				obs := <-optionalResult
				if obs.starts != 1 {
					t.Fatalf("first optional: starts=%d", obs.starts)
				}
				e := obs.err
				if tc.status == 429 {
					var limited *HTTPError
					if !errors.As(e, &limited) || limited.Status != 429 {
						t.Fatalf("optional: %v", e)
					}
				} else if e != nil {
					t.Fatal(e)
				}
			}
			err := <-result
			if tc.status == 429 {
				var limited *HTTPError
				if !errors.As(err, &limited) || limited.Status != 429 || limited.RetryAfter <= 0 || financialStarts != 0 {
					t.Fatalf("queued financial: %v starts=%d", err, financialStarts)
				}
				// Honor the returned shared deadline; don't manually clear the gate or
				// replace the client. The durable worker/restart case lives in quota.sh.
				select {
				case <-time.After(limited.RetryAfter):
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				err = resolve()
			}
			if err != nil || financialStarts != 4 || firstAt.Before(arrive) || firstAt.Before(released) || tc.status == 429 && firstAt.Before(released.Add(5*time.Second)) {
				t.Fatalf("cold solidified receipt: err=%v starts=%d first=%v arrival=%v release=%v", err, financialStarts, firstAt, arrive, released)
			}
			t.Logf("financial arrival to first HTTP: %s; financial HTTP starts: %d", firstAt.Sub(arrive), financialStarts)
		})
	}
}
