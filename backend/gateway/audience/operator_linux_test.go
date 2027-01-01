package audience

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const shop = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const other = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func setup(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if os.Chmod(dir, 0700) != nil || os.WriteFile(filepath.Join(dir, "countries.txt"), []byte("192.0.0.0/8 GB\n192.0.2.0/24 DE\n2001:db8::/32 FR\n"), 0600) != nil {
		t.Fatal("fixture")
	}
	return dir
}
func invoke(dir, op, id, line string, at time.Time) (string, error) {
	var out bytes.Buffer
	err := run([]string{op, dir, id}, strings.NewReader(line), &out, func() time.Time { return at })
	return strings.TrimSpace(out.String()), err
}
func TestWeeklyReport(t *testing.T) {
	dir := setup(t)
	at := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	key := "2026-12-07"
	next := at.Add(24 * time.Hour)
	if _, err := invoke(dir, "record", shop, "invalid\n", at); err == nil {
		t.Fatal("default on")
	}
	out, err := invoke(dir, "both", shop, "", at)
	if err != nil {
		t.Fatal(err)
	}
	revision := strings.TrimPrefix(out, "both ")
	input := fmt.Sprintf("%s %s %d consent=yes 192.0.2.8 mobile\n", shop, revision, at.Unix())
	for _, bad := range []string{strings.Replace(input, "yes", "no", 1), strings.Replace(input, shop, other, 1), strings.Replace(input, "mobile", "fingerprint", 1),
		strings.Replace(input, "192.0.2.8", "192.168.0.1", 1), input + input, strings.Repeat("x", 512), strings.Replace(input, revision, "stale", 1)} {
		if _, err := invoke(dir, "record", shop, bad, at); err == nil {
			t.Fatal("unsafe input")
		}
	}
	if _, err := invoke(dir, "record", shop, input, at.Add(time.Minute)); err == nil {
		t.Fatal("stale event")
	}
	add := func(line string) {
		if _, err := invoke(dir, "record", shop, line, at); err != nil {
			t.Error(err)
		}
	}
	var group sync.WaitGroup
	for i := 0; i < 10; i++ {
		group.Add(1)
		go func() { defer group.Done(); add(input) }()
	}
	group.Wait()
	ipv6 := strings.Replace(strings.Replace(input, "192.0.2.8", "2001:db8::42", 1), "mobile", "tablet", 1)
	add(ipv6)
	hidden, err := Read(dir, shop, key, next)
	if err != nil || hidden.State != "unpublished" || hidden.Countries != nil || hidden.Devices != nil {
		t.Fatal("small cell")
	}
	for i := 1; i < 10; i++ {
		add(ipv6)
	}
	if _, e := Read(dir, shop, key, at); e == nil {
		t.Fatal("open week")
	}
	got, e := Read(dir, shop, key, next)
	if e != nil || got.Countries["DE"] != 10 || got.Countries["FR"] != 10 || got.Devices["mobile"] != 10 || got.Devices["tablet"] != 10 {
		t.Fatal(got, e)
	}
	if b, e := Read(dir, other, key, next); e != nil || b.State != "off" {
		t.Fatal("cross-project")
	}
	data, err := os.ReadFile(filepath.Join(dir, shop+".audience.json"))
	if err != nil || bytes.Contains(data, []byte("192.")) || bytes.Contains(data, []byte("2001:db8")) || bytes.Contains(data, []byte("consent")) {
		t.Fatal("persistent event")
	}
	later := next.Add(4 * week)
	if _, err := Read(dir, shop, key, later); err == nil {
		t.Fatal("retention")
	}
	if _, err := invoke(dir, "prune", shop, "", later); err != nil {
		t.Fatal(err)
	}
	if s, err := load(dir, shop); err != nil || len(s.Weeks) != 0 {
		t.Fatal("prune")
	}
	if _, err := invoke(dir, "off", shop, "", later); err != nil {
		t.Fatal(err)
	}
	if _, err := invoke(dir, "both", shop, "", later); err != nil {
		t.Fatal(err)
	}
	if _, err := invoke(dir, "record", shop, input, at); err == nil {
		t.Fatal("old generation")
	}
}
func TestOperatorSelection(t *testing.T) {
	dir := setup(t)
	at := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	for _, mode := range []string{"country", "device"} {
		out, err := invoke(dir, mode, shop, "", at)
		if err != nil {
			t.Fatal(err)
		}
		revision := strings.Fields(out)[1]
		both := fmt.Sprintf("%s %s %d consent=yes 192.0.2.2 desktop\n", shop, revision, at.Unix())
		if _, err := invoke(dir, "record", shop, both, at); err == nil {
			t.Fatal("extra dimension")
		}
		omit := "desktop"
		if mode == "device" {
			omit = "192.0.2.2"
		}
		if _, err := invoke(dir, "record", shop, strings.Replace(both, omit, "-", 1), at); err != nil {
			t.Fatal(err)
		}
		if _, err := invoke(dir, "both", shop, "", at); err == nil {
			t.Fatal("silent policy change")
		}
		if _, err := invoke(dir, "off", shop, "", at); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, shop+".audience.json")); !os.IsNotExist(err) {
			t.Fatal("file retained")
		}
	}
	if _, err := invoke(dir, "device", "../bad", "", at); err == nil {
		t.Fatal("scope")
	}
	if os.Symlink(filepath.Join(dir, "countries.txt"), filepath.Join(dir, shop+".audience.json")) != nil {
		t.Fatal("symlink fixture")
	}
	if _, err := Read(dir, shop, "2026-11-30", at); err == nil {
		t.Fatal("unexpected file")
	}
}

func TestClosedWeekDoesNotRaceSundayCommit(t *testing.T) {
	dir := setup(t)
	at := time.Date(2026, 12, 13, 23, 59, 59, 0, time.UTC)
	after := at.Add(time.Second)
	key := "2026-12-07"
	mode, err := invoke(dir, "device", shop, "", at)
	if err != nil {
		t.Fatal(err)
	}
	event := fmt.Sprintf("%s %s %d consent=yes - desktop\n", shop, strings.Fields(mode)[1], at.Unix())
	for i := 0; i < 10; i++ {
		if _, err := invoke(dir, "record", shop, event, at); err != nil {
			t.Fatal(err)
		}
	}
	fd, e := os.Open(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer fd.Close()
	if err := syscall.Flock(int(fd.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	pending, err := load(dir, shop)
	if err != nil || observe(&pending, strings.TrimSuffix(event, "\n"), dir, at) != nil {
		t.Fatal("pending write")
	}
	if _, err := Read(dir, shop, key, after); err == nil {
		t.Fatal("exposed pre-commit count")
	}
	if !store(dir, filepath.Join(dir, shop+".audience.json"), pending) {
		t.Fatal("commit")
	}
	if syscall.Flock(int(fd.Fd()), syscall.LOCK_UN) != nil {
		t.Fatal("unlock")
	}
	r, err := Read(dir, shop, key, after)
	if err != nil || r.Devices["desktop"] != 11 {
		t.Fatal("closed count")
	}
	if _, err := invoke(dir, "record", shop, event, after); err == nil {
		t.Fatal("closed week mutated")
	}
}
