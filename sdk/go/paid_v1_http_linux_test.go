package merchant

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type paidV1HandlerRecorder struct {
	*httptest.ResponseRecorder
	statuses []int
}

func (r *paidV1HandlerRecorder) WriteHeader(status int) {
	r.statuses = append(r.statuses, status)
	r.ResponseRecorder.WriteHeader(status)
}

func TestPaidV1HandlerUnknownCommitAndExactReplay(t *testing.T) {
	binding := stockPaidV1Binding()
	dir := t.TempDir()
	record := filepath.Join(dir, "synthetic-credit.json")
	const host = "merchant.example.test"
	const route = "/paid/huetix-v1"
	const foreign = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	// Deliberately tiny synthetic durable journal for the HTTP boundary
	// only, not a concurrency-safe merchant database or payment processor.
	// A new adapter instance reads the same file, never the old closure state.
	newEndpoint := func(project string, dropResult, omitEffect bool, beforeCommit func()) http.Handler {
		t.Helper()
		cfg := PaidV1HandlerConfig{
			HTTPSAuthority: host, Path: route, ProjectID: project,
			LookupSaved: func(_ context.Context, scoped, hint string) (PaidV1Binding, error) {
				if scoped != project || hint != binding.Saved.TradeID {
					return PaidV1Binding{}, errors.New("synthetic invoice absent")
				}
				// Returning A even when B is requested is deliberate:
				// the handler must not trust a cross-project adapter result.
				return binding, nil
			},
			CommitPaid: func(_ context.Context, credit PaidV1Credit) (PaidV1CommitReceipt, error) {
				beforeCommit()
				wire, err := os.ReadFile(record)
				if err == nil {
					var stored PaidV1Credit
					if err := json.Unmarshal(wire, &stored); err != nil {
						return PaidV1CommitReceipt{}, err
					}
					effect := uint8(1)
					if omitEffect {
						effect = 0
					}
					// Even if the adapter surfaces an older readback,
					// the handler itself must refuse different bytes.
					return PaidV1CommitReceipt{Credit: stored, Kind: PaidV1CommitExactReplay, EffectCount: effect}, nil
				}
				if !errors.Is(err, os.ErrNotExist) || project != binding.ProjectID || omitEffect {
					return PaidV1CommitReceipt{}, errors.New("synthetic journal unavailable")
				}
				newWire, err := json.Marshal(credit)
				if err != nil {
					return PaidV1CommitReceipt{}, err
				}
				f, err := os.OpenFile(record, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
				if err != nil {
					return PaidV1CommitReceipt{}, err
				}
				if _, err = f.Write(newWire); err != nil {
					_ = f.Close()
					return PaidV1CommitReceipt{}, err
				}
				if err = f.Sync(); err != nil {
					_ = f.Close()
					return PaidV1CommitReceipt{}, err
				}
				if err = f.Close(); err != nil {
					return PaidV1CommitReceipt{}, err
				}
				parent, err := os.Open(dir)
				if err != nil {
					return PaidV1CommitReceipt{}, err
				}
				defer parent.Close()
				if err = parent.Sync(); err != nil {
					return PaidV1CommitReceipt{}, err
				}
				if dropResult {
					return PaidV1CommitReceipt{}, errors.New("synthetic commit result lost")
				}
				return PaidV1CommitReceipt{Credit: credit, Kind: PaidV1CommitNew, EffectCount: 1}, nil
			},
		}
		h, err := NewPaidV1Handler(cfg)
		if err != nil {
			t.Fatal("invalid fixture callback handler configuration")
		}
		if dropResult {
			cfg.HTTPSAuthority = "192.0.2.10"
			if ipHandler, err := NewPaidV1Handler(cfg); err == nil || ipHandler != nil {
				t.Fatal("constructor accepted a literal IP, which cannot be a stock callback destination")
			}
		}
		return h
	}
	var rec *paidV1HandlerRecorder
	var commits int
	before := func() {
		commits++
		if len(rec.statuses) != 0 || rec.Body.Len() != 0 {
			t.Fatal("handler responded before the merchant reported a commit result")
		}
	}
	deliver := func(h http.Handler, authority, target, body string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
		req.Host = authority
		req.TLS = &tls.ConnectionState{ServerName: host, HandshakeComplete: true}
		req.Header.Set("Content-Type", "application/json")
		rec = &paidV1HandlerRecorder{ResponseRecorder: httptest.NewRecorder()}
		h.ServeHTTP(rec, req)
		if len(rec.statuses) != 1 || rec.statuses[0] != want || rec.Body.Len() != 0 ||
			rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("wrong HTTP acknowledgement boundary")
		}
	}

	first := newEndpoint(binding.ProjectID, true, false, before)
	deliver(first, "wrong.example.test", route, stockPaidV1Golden, http.StatusNotFound)
	deliver(first, host, route+"?x=1", stockPaidV1Golden, http.StatusNotFound)
	deliver(newEndpoint(foreign, false, false, before), host, route, stockPaidV1Golden, http.StatusNotFound)
	if commits != 0 {
		t.Fatal("foreign origin or project entered the merchant commit")
	}
	deliver(first, host, route, stockPaidV1Golden, http.StatusServiceUnavailable)
	frozen, err := os.ReadFile(record)
	if err != nil {
		t.Fatal("unknown response failed to preserve the single synthetic committed record")
	}
	var saved PaidV1Credit
	if err := json.Unmarshal(frozen, &saved); err != nil || saved.Event.ProjectID != binding.ProjectID ||
		saved.Event.WireSHA256 != stockPaidV1SHA || saved.Event.TradeID != binding.Saved.TradeID ||
		saved.KeyVersion != binding.KeyVersion || saved.USDT != binding.Saved.Amount {
		t.Fatal("wrong durable receipt projection")
	}

	fresh := newEndpoint(binding.ProjectID, false, false, before)
	deliver(fresh, host, route, stockPaidV1Golden, http.StatusOK)
	deliver(fresh, host, route, " "+stockPaidV1Golden, http.StatusServiceUnavailable)
	deliver(newEndpoint(binding.ProjectID, false, true, before), host, route, stockPaidV1Golden, http.StatusServiceUnavailable)
	readback, err := os.ReadFile(record)
	if err != nil || string(readback) != string(frozen) || commits != 4 {
		t.Fatal("exact replay or rejected delivery rewrote the one synthetic committed record")
	}
}
