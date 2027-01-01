package tron

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const requestSampleDuration = 15 * time.Minute

// Only these fixed labels can enter a report. Never retain request objects,
// URLs, IDs, query parameters, credentials or response bodies.
var requestClassNames = [...]string{"other", "trx_history", "trc20_history", "solid_block", "solid_tx", "solid_receipt", "full_block", "full_receipt"}

func requestClass(path string) int {
	switch path {
	case "/walletsolidity/getblock":
		return 3
	case "/walletsolidity/gettransactionbyid":
		return 4
	case "/walletsolidity/gettransactioninfobyid":
		return 5
	case "/wallet/getblock":
		return 6
	case "/wallet/gettransactioninfobyid":
		return 7
	}
	if rest, ok := strings.CutPrefix(path, "/v1/accounts/"); ok {
		address, tail, ok := strings.Cut(rest, "/")
		if ok && address != "" {
			switch tail {
			case "transactions":
				return 1
			case "transactions/trc20":
				return 2
			}
		}
	}
	return 0
}

type sampleCounts struct {
	Started        uint64 `json:"started"`
	Completed      uint64 `json:"completed"`
	OK2xx          uint64 `json:"http_2xx,omitempty"`
	Redirect3xx    uint64 `json:"http_3xx,omitempty"`
	Client4xx      uint64 `json:"http_other_4xx,omitempty"`
	Rate429        uint64 `json:"http_429,omitempty"`
	Server5xx      uint64 `json:"http_5xx,omitempty"`
	OtherHTTP      uint64 `json:"http_other,omitempty"`
	TransportError uint64 `json:"transport_error,omitempty"`
	RoundTripUS    uint64 `json:"completed_roundtrip_us,omitempty"`
}

type sampleRow struct {
	Lane     string `json:"lane"`
	Class    string `json:"class"`
	InFlight uint64 `json:"in_flight_at_cutoff"`
	sampleCounts
}
type requestSummary struct {
	StartUTC        time.Time   `json:"start_utc"`
	WindowMS        int64       `json:"window_ms"`
	ReportedAfterMS int64       `json:"reported_after_ms"`
	Started         uint64      `json:"started"`
	Completed       uint64      `json:"completed"`
	InFlight        uint64      `json:"in_flight_at_cutoff"`
	Rate429         uint64      `json:"http_429"`
	Rows            []sampleRow `json:"rows"`
}

type requestWindow struct {
	mu     sync.Mutex
	cutoff time.Time
	rows   [2][len(requestClassNames)]sampleCounts
}

type requestSampler struct {
	now    func() time.Time
	active atomic.Pointer[requestWindow]
}

// EnableRequestSample installs one passive one-shot on this TRON
// client. Call only during configuration, before publication to workers.
// No sampling or timer occurs on clients not explicitly enabled.
func (c *Client) EnableRequestSample(ctx context.Context) {
	c.installRequestSample(time.Now, sampleSchedule(ctx), func(s requestSummary) {
		buf, _ := json.Marshal(s) // fixed numeric fields, labels and the process clock
		slog.Info("TRON request sample v1", "aggregate", string(buf))
	})
}

// No payment worker or shutdown path joins this optional reporter.
func sampleSchedule(ctx context.Context) func(time.Duration, func(), func()) {
	return func(d time.Duration, complete, cancel func()) {
		timer := time.NewTimer(d)
		go func() {
			defer timer.Stop()
			select {
			case <-ctx.Done():
			case <-timer.C:
				if ctx.Err() == nil {
					complete()
					return
				}
			}
			cancel()
		}()
	}
}

func (c *Client) installRequestSample(now func() time.Time, after func(time.Duration, func(), func()), emit func(requestSummary)) {
	if c.sample != nil {
		return
	}
	start := now()
	w := &requestWindow{cutoff: start.Add(requestSampleDuration)}
	t := &requestSampler{now: now}
	t.active.Store(w)
	c.sample = t
	after(requestSampleDuration, func() {
		// Only the timer emits. Formatting and logging never hold the worker lock.
		if t.active.Swap(nil) == nil {
			return
		}
		w.mu.Lock()
		cells := w.rows
		w.mu.Unlock()
		s := requestSummary{StartUTC: start.UTC(), WindowMS: w.cutoff.Sub(start).Milliseconds(), ReportedAfterMS: now().Sub(start).Milliseconds(), Rows: []sampleRow{}}
		for l, row := range cells {
			for k, counts := range row {
				if counts.Started == 0 {
					continue
				}
				s.Rows = append(s.Rows, sampleRow{[...]string{"financial", "preview"}[l], requestClassNames[k], counts.Started - counts.Completed, counts})
				s.Started += counts.Started
				s.Completed += counts.Completed
				s.Rate429 += counts.Rate429
			}
		}
		s.InFlight = s.Started - s.Completed
		emit(s)
	}, func() { t.active.Store(nil) })
}

func (c *Client) doRequest(client *http.Client, r *http.Request, optional bool) (*http.Response, error) {
	t := c.sample
	if t == nil {
		return client.Do(r)
	}
	w := t.active.Load()
	if w == nil {
		return client.Do(r)
	}
	lane := 0
	if optional {
		lane = 1
	}
	cell := &w.rows[lane][requestClass(r.URL.Path)]
	w.mu.Lock()
	began := t.now()
	if !began.Before(w.cutoff) {
		w.mu.Unlock()
		return client.Do(r)
	}
	cell.Started++
	w.mu.Unlock()
	resp, err := client.Do(r)
	w.mu.Lock()
	if end := t.now(); end.Before(w.cutoff) {
		cell.Completed++
		cell.RoundTripUS += uint64(end.Sub(began).Microseconds())
		switch {
		case err != nil || resp == nil:
			cell.TransportError++
		case resp.StatusCode == 429:
			cell.Rate429++
		case resp.StatusCode/100 == 2:
			cell.OK2xx++
		case resp.StatusCode/100 == 3:
			cell.Redirect3xx++
		case resp.StatusCode/100 == 4:
			cell.Client4xx++
		case resp.StatusCode/100 == 5:
			cell.Server5xx++
		default:
			cell.OtherHTTP++
		}
	}
	w.mu.Unlock()
	return resp, err
}
