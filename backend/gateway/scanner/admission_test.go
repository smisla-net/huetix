package scanner

import (
	"context"
	"errors"
	"testing"
	"time"
)

type flipAdmissionSource struct {
	*laneFake
	height       uint64
	flipAt, seen int
}

func (s *flipAdmissionSource) Header(ctx context.Context, height uint64) (Header, error) {
	out, e := s.laneFake.Header(ctx, height)
	if e != nil {
		return out, e
	}
	if height == s.height {
		s.seen++
		if s.seen >= s.flipAt {
			out.Hash = hd(height + 1000).Hash
		}
	}
	return out, nil
}

type admissionMemory struct {
	*mem
	gaps int
}

func (s *admissionMemory) commitAdmissionRange(ctx context.Context, cs []Cursor, h Header, evs []Event) error {
	return s.mem.CommitRange(ctx, cs, h, evs)
}
func (s *admissionMemory) Gap(context.Context, []Cursor, uint64, error) error { s.gaps++; return nil }

func TestCandidateRereadMismatchNeverCallsDurableHalt(t *testing.T) {
	for _, mode := range []string{"saved_anchor", "numeric_tip"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			f, p, r, clock := failoverLanes(t)
			p.finalErr = &rpcCooldownError{after: time.Minute, explicit: true}
			r.head = 12
			flip := &flipAdmissionSource{laneFake: r, height: 10, flipAt: 2}
			if mode == "numeric_tip" {
				flip.height = 12
				flip.flipAt = 1
			}
			f.lanes[1].source = flip
			disk := &admissionMemory{mem: &mem{cur: []Cursor{{Recipient: a, Height: 10, Hash: hd(10).Hash}}}}
			load := func(ctx context.Context) ([]Cursor, error) { return disk.Snapshot(ctx) }
			pass, e := f.Begin(ctx, load)
			if e != nil || pass.Lane != SourceReserve || !pass.NewAdmission || pass.ChangedFinalizedTip {
				t.Fatal(pass, e)
			}
			scan := Scanner{Store: pass.GuardStore(disk), Source: confirmedSource{Source: pass.Source, head: pass.Head}, MaxBlocks: 32, GroupSize: 8}
			moved, e := scan.Step(ctx)
			if moved || !errors.Is(e, ErrAdmissionContradiction) || errors.Is(e, ErrFinality) || disk.halted || disk.commits != 0 || disk.gaps != 0 || len(disk.evs) != 0 || disk.cur[0].Height != 10 {
				t.Fatal("unestablished provider affected the durable scanner", moved, e, disk, flip.methods)
			}
			f.Finish(pass, e)
			if st := f.Status(); st.HeldSource != SourceReserve || st.RecoveryState != "hold" || st.ActiveSource != "none" {
				t.Fatal(st)
			}
			if _, err := f.Begin(ctx, load); !errors.Is(err, ErrSourceHold) {
				t.Fatal("cooling primary must not let untrusted source scan", err)
			}
			*clock = clock.Add(61 * time.Second)
			p.finalErr = nil
			pass, e = f.Begin(ctx, load)
			if e != nil || pass.Lane != SourcePrimary || !pass.NewAdmission {
				t.Fatal("primary should be able to requalify", pass, e)
			}
			f.Finish(pass, nil)
			if st := f.Status(); st.ActiveSource != SourcePrimary || st.RecoveryState != "ready" || st.HeldSource != SourceReserve {
				t.Fatal(st)
			}
		})
	}
}

func TestFirstAdmissionMustCompleteAndTrustedMismatchStillHalts(t *testing.T) {
	ctx := context.Background()
	f, p, r, _ := failoverLanes(t)
	p.head = 10
	disk := &admissionMemory{mem: &mem{cur: []Cursor{{Recipient: a, Height: 10, Hash: hd(10).Hash}}}}
	loads := 0
	load := func(ctx context.Context) ([]Cursor, error) { loads++; return disk.Snapshot(ctx) }
	for _, failure := range []error{ErrStale, errors.New("unknown database outcome")} {
		pass, e := f.Begin(ctx, load)
		if e != nil || !pass.NewAdmission || pass.Lane != SourcePrimary {
			t.Fatal(pass, e)
		}
		f.Finish(pass, failure)
		if st := f.Status(); st.RecoveryState == "ready" || st.ActiveSource != "none" {
			t.Fatal("failed initial pass established", st)
		}
	}
	pass, e := f.Begin(ctx, load)
	if e != nil || !pass.NewAdmission || loads != 3 {
		t.Fatal("admission not rechecked", pass, e, loads)
	}
	scan := Scanner{Store: pass.GuardStore(disk), Source: confirmedSource{Source: pass.Source, head: pass.Head}, MaxBlocks: 32, GroupSize: 8}
	moved, e := scan.Step(ctx)
	if moved || e != nil {
		t.Fatal("checked already-finalized saved anchor should be healthy", moved, e)
	}
	f.Finish(pass, e)
	p.changeFinalized = true
	pass, e = f.Begin(ctx, load)
	if e != nil || pass.NewAdmission || !pass.ChangedFinalizedTip || loads != 3 {
		t.Fatal("successful pass did not establish", pass, e, loads)
	}
	scan.Store = pass.GuardStore(disk)
	scan.Source = confirmedSource{Source: pass.Source, head: pass.Head}
	moved, e = scan.Step(ctx)
	if moved || !errors.Is(e, ErrFinality) || errors.Is(e, ErrAdmissionContradiction) || !disk.halted {
		t.Fatal("trusted contradiction must call ordinary Halt", moved, e, disk)
	}
	f.Finish(pass, e)
	if st := f.Status(); st.RecoveryState != "hold" || len(r.methods) != 0 {
		t.Fatal("trusted incident switched", st, r.methods)
	}
}

func TestAdmissionSnapshotMustStillBeInQualifiedSet(t *testing.T) {
	cold := PinnedPass{NewAdmission: true}
	warm := PinnedPass{NewAdmission: true, admissionAnchors: []Cursor{{Height: 10, Hash: hd(10).Hash}}}
	for _, tc := range []struct {
		name  string
		pass  PinnedPass
		rows  []Cursor
		stale bool
	}{
		{"proven empty remains empty", cold, nil, false},
		{"new obligation after proven empty", cold, []Cursor{{Recipient: a, Height: 10, Hash: hd(10).Hash}}, true},
		{"qualified group remains", warm, []Cursor{{Recipient: a, Height: 10, Hash: hd(10).Hash}}, false},
		{"qualified group disappears", warm, nil, true},
		{"different height replaces group", warm, []Cursor{{Recipient: a, Height: 11, Hash: hd(11).Hash}}, true},
		{"different hash replaces group", warm, []Cursor{{Recipient: a, Height: 10, Hash: hd(11).Hash}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			disk := &admissionMemory{mem: &mem{cur: tc.rows}}
			got, err := tc.pass.GuardStore(disk).Snapshot(context.Background())
			if tc.stale != errors.Is(err, ErrStale) || !tc.stale && (err != nil || len(got) != len(tc.rows)) {
				t.Fatal(got, err)
			}
		})
	}
}
