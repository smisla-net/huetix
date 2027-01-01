// Package audience handles optional operator-side counters for consented
// checkout views. There is no join to invoices or identity-bearing event log.
package audience

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

const (
	week     = 7 * 24 * time.Hour
	minimum  = 10
	maxViews = 1_000_000_000
)

var (
	errRefused  = errors.New("audience data unavailable")
	projectID   = regexp.MustCompile("^prj_[a-f0-9]{32}$")
	countryCode = regexp.MustCompile("^[A-Z]{2}$")
)

type totals struct {
	Countries map[string]int
	Devices   map[string]int
}
type state struct {
	Project  string
	Revision string
	Mode     string
	Weeks    map[string]totals
}

// Report only exposes independent marginal counts. Suppression applies to
// the whole week, so the other dimension cannot reveal a missing total.
type Report struct {
	Week      string         `json:"week"`
	Mode      string         `json:"mode"`
	State     string         `json:"state"`
	Countries map[string]int `json:"countries"`
	Devices   map[string]int `json:"devices"`

	// Bind the read to one project and operator generation, never the wire.
	project  string
	revision string
}

func monday(t time.Time) time.Time {
	d := t.UTC().Truncate(24 * time.Hour)
	return d.AddDate(0, 0, -(int(d.Weekday())+6)%7)
}

func validDevice(d string) bool {
	return d == "mobile" || d == "tablet" || d == "desktop" || d == "unknown"
}

func privateDir(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.IsDir() && info.Mode().Perm() == 0700
}

func load(dir, project string) (state, error) {
	var s state
	if !privateDir(dir) || !projectID.MatchString(project) {
		return s, errRefused
	}
	path := filepath.Join(dir, project+".audience.json")
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return state{Project: project, Mode: "off"}, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 65536 {
		return s, errRefused
	}
	f, err := os.Open(path)
	if err != nil {
		return s, errRefused
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(body) > 65536 || json.Unmarshal(body, &s) != nil {
		return state{}, errRefused
	}
	canonical, err := json.Marshal(s)
	if err != nil || !bytes.Equal(body, canonical) || s.Project != project || !revisionPattern.MatchString(s.Revision) ||
		(s.Mode != "country" && s.Mode != "device" && s.Mode != "both") || s.Weeks == nil || len(s.Weeks) > 5 {
		return state{}, errRefused
	}
	for key, counts := range s.Weeks {
		start, e := time.Parse(time.DateOnly, key)
		if e != nil || start.Weekday() != time.Monday || !validTotals(counts, s.Mode) {
			return state{}, errRefused
		}
	}
	return s, nil
}

var revisionPattern = regexp.MustCompile("^[0-9a-f]{32}$")

func validTotals(n totals, mode string) bool {
	if len(n.Countries) > 250 || n.Countries == nil || n.Devices == nil {
		return false
	}
	var countries, devices int
	for k, v := range n.Countries {
		if (k != "unknown" && !countryCode.MatchString(k)) || v < 1 || v > maxViews-countries {
			return false
		}
		countries += v
	}
	for k, v := range n.Devices {
		if !validDevice(k) || v < 1 || v > maxViews-devices {
			return false
		}
		devices += v
	}
	switch mode {
	case "country":
		return countries > 0 && devices == 0
	case "device":
		return devices > 0 && countries == 0
	case "both":
		return countries > 0 && countries == devices
	}
	return false
}

// Read never creates files or reads a prefix catalogue. Only completed
// UTC weeks are available, for four weeks after each week closes.
func Read(dir, project, key string, now time.Time) (Report, error) {
	start, err := time.Parse(time.DateOnly, key)
	current := monday(now)
	if err != nil || start.Weekday() != time.Monday || !start.Before(current) || start.Before(current.Add(-4*week)) {
		return Report{}, errRefused
	}
	// A writer may be committing Sunday's final view across Monday 00:00.
	// Do not release an intermediate count or queue behind the operator.
	unlock, err := lockReader(dir)
	if err != nil {
		return Report{}, err
	}
	defer unlock()
	s, err := load(dir, project)
	if err != nil {
		return Report{}, err
	}
	out := Report{Week: key, Mode: s.Mode, State: "unpublished", project: project, revision: s.Revision}
	if s.Mode == "off" {
		out.State = "off"
		return out, nil
	}
	n, ok := s.Weeks[key]
	if !ok {
		return out, nil
	}
	for _, m := range []map[string]int{n.Countries, n.Devices} {
		for _, v := range m {
			if v < minimum {
				return out, nil
			}
		}
	}
	out.State = "available"
	out.Countries, out.Devices = n.Countries, n.Devices
	return out, nil
}

// StillCurrent rechecks the requested closed week after a potentially slow
// authorization check. An OFF/on cycle invalidates even identical totals.
// The second nonblocking shared read is the policy snapshot for this response;
// it does not hold a lock during network I/O or fence changes after the read.
func (r Report) StillCurrent(dir string, now time.Time) bool {
	current, err := Read(dir, r.project, r.Week, now)
	return err == nil && current.revision == r.revision && current.Mode == r.Mode && current.State == r.State &&
		maps.Equal(current.Countries, r.Countries) && maps.Equal(current.Devices, r.Devices)
}
