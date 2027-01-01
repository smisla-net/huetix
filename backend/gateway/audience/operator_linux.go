package audience

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Run is for the installation operator and its trusted local edge adapter.
// Only "record" reads stdin. Never print the input, an address or a filename.
func Run(args []string, in io.Reader, out io.Writer) error {
	return run(args, in, out, time.Now)
}

func lockReader(dir string) (func(), error) {
	if !privateDir(dir) {
		return nil, errRefused
	}
	fd, err := os.Open(dir)
	if err != nil {
		return nil, errRefused
	}
	if syscall.Flock(int(fd.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil {
		fd.Close()
		return nil, errRefused
	}
	return func() { fd.Close() }, nil
}

func run(args []string, in io.Reader, out io.Writer, clock func() time.Time) error {
	if len(args) != 3 || !privateDir(args[1]) || !projectID.MatchString(args[2]) {
		return errRefused
	}
	op, dir, id := args[0], args[1], args[2]
	var line string
	if op == "record" {
		// Receive one message before taking the lock. A stalled sender cannot
		// prevent an operator from switching off or deleting the counters.
		body, err := io.ReadAll(io.LimitReader(in, 257))
		if err != nil || len(body) > 256 || !strings.HasSuffix(string(body), "\n") {
			return errRefused
		}
		line = string(body[:len(body)-1])
	}
	lock, err := os.Open(dir)
	if err != nil {
		return errRefused
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX) != nil {
		return errRefused
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	s, err := load(dir, id)
	if err != nil {
		return errRefused
	}
	path := filepath.Join(dir, id+".audience.json")
	if op == "off" {
		if e := os.Remove(path); e != nil && !os.IsNotExist(e) {
			return errRefused
		}
		if lock.Sync() != nil {
			return errRefused
		}
		_, err = fmt.Fprintln(out, "off")
		return err
	}
	now := clock().UTC()
	prune := false
	for key := range s.Weeks {
		start, _ := time.Parse(time.DateOnly, key)
		if start.After(monday(now)) {
			return errRefused
		}
		if start.Before(monday(now).Add(-4 * week)) {
			delete(s.Weeks, key)
			prune = true
		}
	}
	switch op {
	case "country", "device", "both":
		if s.Mode != "off" {
			return errRefused
		}
		if op != "device" {
			if _, e := lookup(dir, netip.Addr{}); e != nil {
				return errRefused
			}
		}
		// Public generation marker invalidates observations queued before OFF.
		revision := make([]byte, 16)
		if _, err = rand.Read(revision); err != nil {
			return errRefused
		}
		s = state{Project: id, Revision: hex.EncodeToString(revision), Mode: op, Weeks: make(map[string]totals)}
	case "record":
		if s.Mode == "off" || observe(&s, line, dir, now) != nil || !monday(now).Equal(monday(clock())) {
			return errRefused
		}
	case "status", "prune":
		if !prune {
			_, err = fmt.Fprintln(out, strings.TrimSpace(s.Mode+" "+s.Revision))
			return err
		}
	default:
		return errRefused
	}
	if !store(dir, path, s) || lock.Sync() != nil {
		return errRefused
	}
	if op != "record" {
		_, err = fmt.Fprintln(out, s.Mode, s.Revision)
	}
	return err
}

func store(dir, path string, s state) bool {
	data, err := json.Marshal(s)
	if err != nil || len(data) > 65536 {
		return false
	}
	f, err := os.CreateTemp(dir, ".audience-*")
	if err != nil {
		return false
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if f.Close() != nil || err != nil {
		return false
	}
	return os.Rename(f.Name(), path) == nil
}

func observe(s *state, line, dir string, now time.Time) error {
	fields := strings.Split(line, " ")
	if len(fields) != 6 || fields[0] != s.Project || fields[1] != s.Revision || fields[3] != "consent=yes" {
		return errRefused
	}
	stamp, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || stamp > now.Unix() || stamp < now.Unix()-30 || !monday(time.Unix(stamp, 0)).Equal(monday(now)) {
		return errRefused
	}
	key := monday(now).Format(time.DateOnly)
	n, ok := s.Weeks[key]
	if !ok {
		n = totals{Countries: map[string]int{}, Devices: map[string]int{}}
	}
	ip, device := fields[4], fields[5]
	if s.Mode == "device" {
		if ip != "-" {
			return errRefused
		}
	} else {
		addr, err := netip.ParseAddr(ip)
		if err != nil || addr.Zone() != "" || !addr.IsGlobalUnicast() || addr.IsPrivate() {
			return errRefused
		}
		country, err := lookup(dir, addr.Unmap())
		if err != nil {
			return errRefused
		}
		n.Countries[country]++
	}
	if s.Mode == "country" {
		if device != "-" {
			return errRefused
		}
	} else {
		if !validDevice(device) {
			return errRefused
		}
		n.Devices[device]++
	}
	if !validTotals(n, s.Mode) {
		return errRefused
	}
	s.Weeks[key] = n
	return nil
}

// The trusted operator supplies an offline IPv4/IPv6 country catalogue.
// A miss is unknown. Never fall back to an HTTP geolocation provider.
func lookup(dir string, addr netip.Addr) (string, error) {
	path := filepath.Join(dir, "countries.txt")
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 || st.Size() < 1 || st.Size() > 32<<20 {
		return "", errRefused
	}
	f, err := os.Open(path)
	if err != nil {
		return "", errRefused
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	best, country := -1, "unknown"
	count := 0
	for scan.Scan() {
		prefix, code, ok := strings.Cut(scan.Text(), " ")
		net, err := netip.ParsePrefix(prefix)
		if !ok || err != nil || !countryCode.MatchString(code) || net != net.Masked() || net.Addr().Is4In6() || net.Bits() == 0 {
			return "", errRefused
		}
		count++
		if net.Contains(addr) && net.Bits() >= best {
			if net.Bits() == best && code != country {
				return "", errRefused
			}
			country, best = code, net.Bits()
		}
	}
	if scan.Err() != nil || count == 0 {
		return "", errRefused
	}
	return country, nil
}
