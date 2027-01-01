package telegramdelivery

import (
	"context"
	"net/http"
	"net/http/httptrace"
	"sync"
	"time"
)

// deliveryWireContext keeps a request coupled to shutdown until Client.Do
// returns final 200 headers and the still-live step admits their body read.
// First bytes, informational responses and partial headers do not qualify.
// The existing HTTP and step deadlines, and the normal ACK parser, still apply.
func deliveryWireContext(step context.Context) (context.Context, func() bool, func(int) bool, func()) {
	deadline := time.Now().Add(deliveryHTTPBudget)
	if earlier, ok := step.Deadline(); ok && earlier.Before(deadline) {
		deadline = earlier
	}
	wire, cancel := context.WithDeadline(context.WithoutCancel(step), deadline)
	var mu sync.Mutex
	admitted, accepted := false, false
	cancelBeforeFinal := func() {
		mu.Lock()
		defer mu.Unlock()
		if !accepted && step.Err() != nil {
			cancel()
		}
	}
	stopWatch := context.AfterFunc(step, cancelBeforeFinal)
	wire = httptrace.WithClientTrace(wire, &httptrace.ClientTrace{
		// An already admitted Do can still be waiting for a connection.
		// Check shutdown there as well, without authorizing another request.
		GetConn: func(string) { cancelBeforeFinal() },
		GotConn: func(httptrace.GotConnInfo) { cancelBeforeFinal() },
	})
	cancelBeforeFinal()
	admit := func() bool {
		mu.Lock()
		defer mu.Unlock()
		if admitted || wire.Err() != nil || step.Err() != nil {
			return false
		}
		admitted = true
		return true
	}
	observeFinal := func(status int) bool {
		mu.Lock()
		defer mu.Unlock()
		if !admitted || wire.Err() != nil || step.Err() != nil {
			cancel()
			return false
		}
		accepted = status == http.StatusOK
		return true
	}
	return wire, admit, observeFinal, func() {
		stopWatch()
		cancel()
	}
}
