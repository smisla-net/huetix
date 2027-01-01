package scanner

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// USDCAttemptSample is a one-shot, per-client, private observation. It never
// holds a lock across transport I/O or log publication.
type USDCAttemptSample struct {
	base            http.RoundTripper
	active          atomic.Bool
	finished        atomic.Bool
	mu              sync.Mutex
	began, deadline time.Time
	cells           [2][5]attemptCounts
}

type attemptCounts struct {
	Starts       uint64 `json:"starts"`
	Retries      uint64 `json:"retry_starts"`
	OK           uint64 `json:"http_2xx"`
	Limited      uint64 `json:"http_429"`
	OtherHTTP    uint64 `json:"other_http"`
	NoResponse   uint64 `json:"no_response"`
	Unobserved   uint64 `json:"unobserved_at_cutoff"`
	HeaderMicros uint64 `json:"completed_transport_us"`
}

type attemptRow struct {
	Lane   string `json:"lane"`
	Method string `json:"method"`
	attemptCounts
}
type USDCAttemptReport struct {
	Complete     bool         `json:"complete"`
	WindowMillis int64        `json:"observed_ms"`
	Rows         []attemptRow `json:"rows"`
}

const (
	financialLane uint8 = iota
	previewLane
)

type attemptTagKey struct{}
type attemptTag struct {
	lane, method uint8
	retry        bool
}

func rpcMethodClass(method string) uint8 {
	switch method {
	case "eth_chainId":
		return 0
	case "eth_getBlockByNumber":
		return 1
	case "eth_getLogs":
		return 2
	case "eth_getTransactionReceipt":
		return 3
	default:
		return 4
	}
}

// EnableUSDCAttemptSample must only be called on the dedicated USDC client
// during setup, before it is published to any other goroutine.
func (h *HTTP) EnableUSDCAttemptSample() *USDCAttemptSample {
	if h.usdcSample != nil {
		return h.usdcSample
	}
	s := &USDCAttemptSample{base: h.client.Transport}
	h.usdcSample, h.client.Transport = s, s
	return s
}

func (s *USDCAttemptSample) CloseIdleConnections() {
	if idle, ok := s.base.(interface{ CloseIdleConnections() }); ok {
		idle.CloseIdleConnections()
	}
}

func (s *USDCAttemptSample) RoundTrip(r *http.Request) (*http.Response, error) {
	tag, ok := r.Context().Value(attemptTagKey{}).(attemptTag)
	if !ok || !s.active.Load() {
		return s.base.RoundTrip(r)
	}
	s.mu.Lock()
	start := time.Now()
	if !s.active.Load() || !start.Before(s.deadline) {
		s.mu.Unlock()
		return s.base.RoundTrip(r)
	}
	cell := &s.cells[tag.lane][tag.method]
	cell.Starts++
	if tag.retry {
		cell.Retries++
	}
	s.mu.Unlock()
	resp, err := s.base.RoundTrip(r)
	end := time.Now()
	s.mu.Lock()
	if s.active.Load() && end.Before(s.deadline) {
		switch {
		case resp == nil || err != nil:
			cell.NoResponse++
		case resp.StatusCode == 429:
			cell.Limited++
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			cell.OK++
		default:
			cell.OtherHTTP++
		}
		cell.HeaderMicros += uint64(end.Sub(start).Microseconds())
	}
	s.mu.Unlock()
	return resp, err
}

// Start runs a single sample asynchronously. The returned cancellation never
// waits for the reporter or the log sink. An incomplete window is not published.
func (s *USDCAttemptSample) Start(ctx context.Context, emit func(USDCAttemptReport)) context.CancelFunc {
	sampleCtx, cancel := context.WithCancel(ctx)
	go s.run(sampleCtx, 15*time.Minute, emit)
	return cancel
}

func (s *USDCAttemptSample) run(ctx context.Context, period time.Duration, emit func(USDCAttemptReport)) {
	s.mu.Lock()
	if !s.began.IsZero() || ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	s.began = time.Now()
	s.deadline = s.began.Add(period)
	s.active.Store(true)
	s.mu.Unlock()
	timer := time.NewTimer(time.Until(s.deadline))
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
	s.mu.Lock()
	s.active.Store(false)
	s.finished.Store(true)
	if ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	report := USDCAttemptReport{Complete: true, WindowMillis: s.deadline.Sub(s.began).Milliseconds(), Rows: []attemptRow{}}
	for i, lane := range [...]string{"financial", "preview"} {
		for j, method := range [...]string{"chain", "block", "logs", "receipt", "other"} {
			if c := s.cells[i][j]; c.Starts != 0 {
				c.Unobserved = c.Starts - (c.OK + c.Limited + c.OtherHTTP + c.NoResponse)
				report.Rows = append(report.Rows, attemptRow{lane, method, c})
			}
		}
	}
	s.mu.Unlock()
	emit(report)
}
