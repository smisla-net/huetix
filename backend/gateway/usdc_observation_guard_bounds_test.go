package gateway

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
)

func TestUSDCObservationReadinessBounds(t *testing.T) {
	now := time.Now()
	h := scanner.Header{Height: 101, Hash: "saved", Time: uint64(now.Unix())}
	for _, tc := range []struct {
		name            string
		latest, checked scanner.Header
		viewAt, proofAt time.Time
		want            bool
	}{
		{"fresh", h, h, now, now, true},
		{"other hash at same height", scanner.Header{Height: h.Height, Hash: "other", Time: h.Time}, h, now, now, false},
		{"cursor ahead", scanner.Header{Height: h.Height - 1, Hash: h.Hash, Time: h.Time}, h, now, now, false},
		{"too far behind", scanner.Header{Height: h.Height + 9, Hash: "higher", Time: h.Time}, h, now, now, false},
		{"source head too old", scanner.Header{Height: h.Height, Hash: h.Hash, Time: h.Time - 70}, h, now, now, false},
		{"source head too far in future", scanner.Header{Height: h.Height, Hash: h.Hash, Time: h.Time + 40}, h, now, now, false},
		{"expired source check", h, h, now.Add(-30 * time.Second), now, false},
		{"expired per-recipient check", h, h, now, now.Add(-30 * time.Second), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := USDCObservationWorker{readyMaxLag: 8, readyView: usdcReadyView{head: tc.latest, at: tc.viewAt,
				proof: map[string]usdcReadyProof{"project-address": {checkpoint: tc.checked, at: tc.proofAt}}}}
			if _, ready := w.readyProof("project-address"); ready != tc.want {
				t.Fatal("unexpected readiness proof", ready)
			}
			if _, ready := w.readyProof("different-address"); ready {
				t.Fatal("proof reused for another scope")
			}
		})
	}
}

func TestUSDCObservationUnprovenHeaderDoesNotReachPG(t *testing.T) {
	cp := []scanner.Cursor{{Recipient: "fixture", Height: 200, Hash: "saved"}}
	observed := scanner.Header{Height: 200, Hash: "contradicted"}
	calls := 0
	s := usdcObservationRange{recheck: func(context.Context, uint64) (scanner.Header, error) {
		calls++
		return scanner.Header{Height: 200, Hash: "saved"}, nil
	}}
	if err := s.Halt(t.Context(), cp, observed); !errors.Is(err, scanner.ErrAdmissionContradiction) || calls != 0 {
		t.Fatal("candidate could write a hold", err, calls)
	}
	s.established = true
	if err := s.Halt(t.Context(), cp, scanner.Header{Height: 201, Hash: "inconsistent new tip"}); !errors.Is(err, scanner.ErrInvalid) || calls != 0 {
		t.Fatal("uncommitted tip could write an old hold", err, calls)
	}
	if err := s.Halt(t.Context(), cp, observed); !errors.Is(err, scanner.ErrInvalid) || calls != 1 {
		t.Fatal("single irreproducible discrepancy could write a hold", err, calls)
	}
}
