package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bscsettings"
	"github.com/smisla-net/huetix/backend/gateway/scanner"
)

func TestUSDCObservationFailureLabels(t *testing.T) {
	for label, cause := range map[string]error{
		"head_not_fresh": errUSDCHeadNotFresh,
		"held":           errUSDCDurableHold,
		"unavailable":    scanner.ErrUnavailable,
		"other":          errors.New("private failure"),
	} {
		var reports usdcObservationLog
		var buf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&buf, nil))
		reports.emit(time.Now(), logger, false, fmt.Errorf("private details: %w", cause), 5*time.Second)
		var fields map[string]any
		if err := json.Unmarshal(buf.Bytes(), &fields); err != nil || fields["state"] != label ||
			strings.Contains(buf.String(), "private") {
			t.Fatalf("expected a sanitized %s record", label)
		}
	}
}

func TestUSDCObservationReport(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		hint   string
		wait   time.Duration
	}{
		{"explicit", http.StatusTooManyRequests, "3600", time.Hour},
		{"service", http.StatusServiceUnavailable, "1800", 30 * time.Minute},
		{"automatic", http.StatusTooManyRequests, "", 40 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.hint != "" {
					w.Header().Set("Retry-After", tc.hint)
				}
				http.Error(w, "private response text", tc.status)
			}))
			defer endpoint.Close()
			src, err := scanner.NewHTTP(endpoint.URL+"/private-key", 8192)
			if err != nil {
				t.Fatal(err)
			}
			defer src.Close()
			_, limit := src.Finalized(t.Context())
			if limit == nil {
				t.Fatal("accepted throttled request")
			}
			r := usdcRuntime{workspace: new(bscsettings.Store)}
			delay, next := r.observationDelay(false, false, limit, 0)
			if delay != tc.wait || next != 1 {
				t.Fatalf("wrong scheduling decision: %v, attempt %d", delay, next)
			}
			var buf bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&buf, nil))
			var reports usdcObservationLog
			now := time.Unix(1720000000, 0)
			reports.emit(now, logger, false, nil, 2*time.Second)
			if buf.Len() != 0 {
				t.Fatal("idle loop reported progress")
			}
			reports.emit(now, logger, false, fmt.Errorf("private request: %w", limit), delay)
			line := buf.String()
			var fields map[string]any
			if err := json.Unmarshal(buf.Bytes(), &fields); err != nil || len(fields) != 7 ||
				fields["state"] != "throttled" || fields["level"] != "WARN" ||
				fields["http_429"] != (tc.status == 429) || fields["explicit_retry_after"] != (tc.hint != "") ||
				fields["delay_ms"] != float64(tc.wait.Milliseconds()) ||
				strings.Contains(line, endpoint.URL) || strings.Contains(line, "private") {
				t.Fatal("missing cooldown or unsafe log record")
			}
			buf.Reset()
			reports.emit(now.Add(time.Second), logger, false, errors.New("private failure"), 5*time.Second)
			if buf.Len() != 0 {
				t.Fatal("short repeated failure was not suppressed")
			}
			if delay >= time.Minute {
				reports.emit(now.Add(2*time.Second), logger, false, limit, delay)
				if buf.Len() == 0 {
					t.Fatal("long wait hidden by the normal log interval")
				}
				buf.Reset()
			}
			reports.emit(now.Add(delay), logger, true, nil, 250*time.Millisecond)
			reports.emit(now.Add(delay+time.Second), logger, true, nil, 250*time.Millisecond)
			if err := json.Unmarshal(buf.Bytes(), &fields); err != nil || fields["state"] != "advanced" || fields["level"] != "INFO" {
				t.Fatal("expected a single progress record, independent of warnings")
			}
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				if !usdcSleep(t.Context(), delay) || time.Since(start) != tc.wait {
					t.Fatal("observer woke before provider deadline")
				}
				ctx, cancel := context.WithCancel(t.Context())
				time.AfterFunc(time.Second, cancel)
				if usdcSleep(ctx, delay) || time.Since(start) != tc.wait+time.Second {
					t.Fatal("stopping the generation did not interrupt the wait")
				}
			})
		})
	}
}
