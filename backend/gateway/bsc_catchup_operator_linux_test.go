//go:build linux

package gateway

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
	"golang.org/x/sys/unix"
)

func catchUpTestDirectory(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if err := os.Chmod(d, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{catchUpArmName, catchUpReportName} {
		p := filepath.Join(d, name)
		if err := unix.Mkfifo(p, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func catchUpTestRead(t *testing.T, directory string) int {
	t.Helper()
	fd, err := unix.Open(filepath.Join(directory, catchUpReportName), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	return fd
}

func catchUpTestStart(t *testing.T, d string, arm catchUpArmFunc) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runBSCCatchUpOperator(ctx, d, arm)
	}()
	t.Cleanup(func() {
		cancel()
		catchUpTestJoin(t, done)
	})
	return cancel, done
}

func catchUpTestJoin(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("operator capture did not exit")
	}
}

func catchUpTestWriter(t *testing.T, directory string) int {
	t.Helper()
	p := filepath.Join(directory, catchUpArmName)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		fd, err := unix.Open(p, unix.O_WRONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if err == nil {
			return fd
		}
		if err != unix.ENXIO {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("operator never listened on private FIFO")
	return -1
}

func catchUpTestPulse(t *testing.T, directory, value string) {
	t.Helper()
	fd := catchUpTestWriter(t, directory)
	defer unix.Close(fd)
	if n, err := unix.Write(fd, []byte(value)); err != nil || n != len(value) {
		t.Fatal(n, err)
	}
}

func catchUpTestReport(r scanner.CatchUpDiagnosticReport) <-chan scanner.CatchUpDiagnosticReport {
	ch := make(chan scanner.CatchUpDiagnosticReport, 1)
	ch <- r
	close(ch)
	return ch
}

func TestCatchUpOperatorIsManualOneShotAcrossRestart(t *testing.T) {
	d := catchUpTestDirectory(t)
	fd := catchUpTestRead(t, d)
	var armed atomic.Int32
	begin := func() (<-chan scanner.CatchUpDiagnosticReport, bool) {
		armed.Add(1)
		return catchUpTestReport(scanner.CatchUpDiagnosticReport{Completion: "deadline"}), true
	}
	_, done := catchUpTestStart(t, d, begin)
	writer := catchUpTestWriter(t, d)
	if armed.Load() != 0 {
		t.Fatal("opening descriptors armed before explicit command")
	}
	n, err := unix.Write(writer, []byte("1"))
	_ = unix.Close(writer)
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	catchUpTestJoin(t, done)
	buf := make([]byte, catchUpWireLimit)
	n, err = unix.Read(fd, buf)
	if err != nil || n == 0 || strings.Count(string(buf[:n]), "\n") != 1 {
		t.Fatal(n, err)
	}
	var out struct {
		Schema       string                          `json:"schema"`
		DurationUnit string                          `json:"duration_unit"`
		Completion   string                          `json:"completion"`
		Passes       []scanner.CatchUpPassDiagnostic `json:"passes"`
	}
	if err := json.Unmarshal(buf[:n], &out); err != nil || out.Schema != "huetix-bsc-catch-up-v1" ||
		out.DurationUnit != "ns" || out.Completion != "deadline" || out.Passes == nil || len(out.Passes) != 0 {
		t.Fatalf("no eligible lag must be an empty report: %+v %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(d, catchUpUsedName)); err != nil {
		t.Fatal("missing one-shot marker", err)
	}
	_, afterRestart := catchUpTestStart(t, d, begin)
	catchUpTestJoin(t, afterRestart)
	if armed.Load() != 1 {
		t.Fatal("re-armed same request")
	}
	if fd, err := unix.Open(filepath.Join(d, catchUpArmName), unix.O_WRONLY|unix.O_NONBLOCK, 0); err != unix.ENXIO {
		if err == nil {
			_ = unix.Close(fd)
		}
		t.Fatal("listener still open after capture or restart", err)
	}
}

func TestCatchUpOperatorNoReaderOrInvalidPulseDoesNotArm(t *testing.T) {
	for _, tc := range []struct {
		name, pulse string
		reader      bool
	}{{"no-reader", "1", false}, {"invalid", "11", true}} {
		t.Run(tc.name, func(t *testing.T) {
			d := catchUpTestDirectory(t)
			if tc.reader {
				catchUpTestRead(t, d)
			}
			_, done := catchUpTestStart(t, d, func() (<-chan scanner.CatchUpDiagnosticReport, bool) {
				t.Error("invalid request armed")
				return nil, false
			})
			catchUpTestPulse(t, d, tc.pulse)
			catchUpTestJoin(t, done)
			if _, err := os.Lstat(filepath.Join(d, catchUpUsedName)); !os.IsNotExist(err) {
				t.Fatal("never-armed request left a marker", err)
			}
		})
	}
}

func TestCatchUpOperatorRejectsNonprivateAndSymlinks(t *testing.T) {
	for _, target := range []string{"directory-mode", "fifo-mode", "ancestor-symlink", "ordinary-file"} {
		t.Run(target, func(t *testing.T) {
			d := catchUpTestDirectory(t)
			var err error
			switch target {
			case "directory-mode":
				err = os.Chmod(d, 0755)
			case "fifo-mode":
				err = os.Chmod(filepath.Join(d, catchUpArmName), 0660)
			case "ancestor-symlink":
				p := filepath.Join(t.TempDir(), "alias")
				err = os.Symlink(filepath.Dir(d), p)
				d = filepath.Join(p, filepath.Base(d))
			case "ordinary-file":
				p := filepath.Join(d, catchUpArmName)
				if err = os.Remove(p); err == nil {
					err = os.WriteFile(p, []byte("1"), 0600)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			_, done := catchUpTestStart(t, d, func() (<-chan scanner.CatchUpDiagnosticReport, bool) {
				t.Error("unsafe directory/FIFO armed")
				return nil, false
			})
			catchUpTestJoin(t, done)
		})
	}
	uid := uint32(os.Geteuid())
	if catchUpFIFO(unix.Stat_t{Mode: unix.S_IFIFO | 0600, Uid: uid + 1, Nlink: 1}, uid) ||
		catchUpPrivateDirectory(unix.Stat_t{Mode: unix.S_IFDIR | 0700, Uid: uid + 1}, uid) {
		t.Fatal("incorrect file or directory owner accepted")
	}
}

func TestCatchUpOperatorRefusesSwappedReportAndCancellation(t *testing.T) {
	t.Run("replacement", func(t *testing.T) {
		d := catchUpTestDirectory(t)
		catchUpTestRead(t, d)
		_, done := catchUpTestStart(t, d, func() (<-chan scanner.CatchUpDiagnosticReport, bool) {
			t.Error("swapped sink armed")
			return nil, false
		})
		writer := catchUpTestWriter(t, d)
		defer unix.Close(writer)
		p := filepath.Join(d, catchUpReportName)
		if err := os.Rename(p, p+".original"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(p+".original", p); err != nil {
			t.Fatal(err)
		}
		if n, err := unix.Write(writer, []byte("1")); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		catchUpTestJoin(t, done)
	})
	t.Run("cancel-before-arm", func(t *testing.T) {
		d := catchUpTestDirectory(t)
		cancel, done := catchUpTestStart(t, d, func() (<-chan scanner.CatchUpDiagnosticReport, bool) {
			t.Error("cancelled wait armed")
			return nil, false
		})
		writer := catchUpTestWriter(t, d)
		_ = unix.Close(writer)
		cancel()
		catchUpTestJoin(t, done)
		if _, err := os.Lstat(filepath.Join(d, catchUpUsedName)); !os.IsNotExist(err) {
			t.Fatal("unexpected attempt marker", err)
		}
	})
	t.Run("cancel-during-window", func(t *testing.T) {
		d := catchUpTestDirectory(t)
		fd := catchUpTestRead(t, d)
		armed := make(chan struct{})
		report := make(chan scanner.CatchUpDiagnosticReport, 1)
		cancel, done := catchUpTestStart(t, d, func() (<-chan scanner.CatchUpDiagnosticReport, bool) {
			close(armed)
			return report, true
		})
		catchUpTestPulse(t, d, "1")
		catchUpTestJoin(t, armed)
		cancel()
		catchUpTestJoin(t, done)
		report <- scanner.CatchUpDiagnosticReport{Completion: "deadline"}
		var b [1]byte
		if n, err := unix.Read(fd, b[:]); n != 0 || err != nil {
			t.Fatal("cancelled window published a report", n, err)
		}
	})
}

func TestCatchUpOperatorClosedReaderCannotInterruptWorker(t *testing.T) {
	d := catchUpTestDirectory(t)
	fd, err := unix.Open(filepath.Join(d, catchUpReportName), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	waiting := make(chan struct{})
	report := make(chan scanner.CatchUpDiagnosticReport, 1)
	_, done := catchUpTestStart(t, d, func() (<-chan scanner.CatchUpDiagnosticReport, bool) {
		close(waiting)
		return report, true
	})
	catchUpTestPulse(t, d, "1")
	catchUpTestJoin(t, waiting)
	_ = unix.Close(fd)
	report <- scanner.CatchUpDiagnosticReport{Completion: "deadline"}
	catchUpTestJoin(t, done)
}

func TestCatchUpWireAcceptsOnlyBoundedNumericReport(t *testing.T) {
	pass := scanner.CatchUpPassDiagnostic{CommittedSpan: 4, LearnedSpan: 4, ScannerEntered: true,
		RangeHalves: 3, RPCCalls: 8, Elapsed: 1_000_000_000,
		RPCElapsed: 799_000_000, CommitRangeElapsed: 1_000_000, OtherElapsed: 200_000_000, Outcome: "advanced"}
	passes := make([]scanner.CatchUpPassDiagnostic, 10)
	for i := range passes {
		passes[i] = pass
	}
	out := catchUpWire(scanner.CatchUpDiagnosticReport{Completion: "limit", Passes: passes})
	if len(out) == 0 || len(out) > catchUpWireLimit || !strings.Contains(string(out), `"RPCCalls":8`) {
		t.Fatal(len(out))
	}
	if catchUpWire(scanner.CatchUpDiagnosticReport{Completion: "limit", Passes: append(passes, pass)}) != nil {
		t.Fatal("eleventh pass accepted")
	}
	slow := pass
	slow.Elapsed, slow.OtherElapsed = 31*time.Second, 31*time.Second-pass.RPCElapsed-pass.CommitRangeElapsed
	if catchUpWire(scanner.CatchUpDiagnosticReport{Completion: "deadline", Passes: []scanner.CatchUpPassDiagnostic{slow}}) != nil {
		t.Fatal("over-budget report accepted")
	}
	if catchUpWire(scanner.CatchUpDiagnosticReport{Completion: "secret info"}) != nil {
		t.Fatal("unsafe completion accepted")
	}
	pass.Outcome = "secret info"
	if catchUpWire(scanner.CatchUpDiagnosticReport{Completion: "deadline", Passes: []scanner.CatchUpPassDiagnostic{pass}}) != nil {
		t.Fatal("unsafe outcome accepted")
	}
}
