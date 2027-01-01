// Package maintenance coordinates the Workspace owner, an isolated PostgreSQL
// backup worker and an optional operator-commissioned release runner.
package maintenance

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const Directory = "/run/huetix-maintenance"

var ErrConflict = errors.New("maintenance state changed")
var idPattern = regexp.MustCompile("^[0-9a-f]{32}$")

type Target struct {
	Version string `json:"version"`
	Image   string `json:"image"`
	Build   string `json:"build"`
	Expires int64  `json:"expires"`
}
type Schedule struct {
	Started int64  `json:"started,omitempty"`
	ID      string `json:"id"`
	At      int64  `json:"at"`
	Backup  string `json:"backup"`
	Source  string `json:"source"`
	Target  Target `json:"target"`
	State   string `json:"state"`
}
type View struct {
	Backup   string    `json:"backup"`
	Source   string    `json:"source"`
	Status   string    `json:"status"`
	Created  int64     `json:"created"`
	Schedule *Schedule `json:"schedule,omitempty"`
	Runner   bool      `json:"runner"`
}
type Store struct{ Dir string }

func randomID() string { var r [16]byte; rand.Read(r[:]); return hex.EncodeToString(r[:]) }

// Always publish complete jobs and receipts. The process that checks and
// replaces an existing schedule must hold the directory lock throughout.
func (s Store) put(name string, data []byte) error {
	f, err := os.CreateTemp(s.Dir, ".job-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(s.Dir, name))
	}
	if err != nil {
		return err
	}
	d, err := os.Open(s.Dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
func (s Store) read(name string) (string, error) {
	path := filepath.Join(s.Dir, name)
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 4096 {
		return "", ErrConflict
	}
	f, err := openRegular(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	checked, e := f.Stat()
	if e != nil || !os.SameFile(fi, checked) || (name == "backup.result" && s.Dir == Directory && !trustedResult(checked)) {
		return "", ErrConflict
	}
	b, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(b) > 4096 {
		return "", ErrConflict
	}
	return strings.TrimSpace(string(b)), nil
}
func (s Store) View(now int64) (View, error) {
	v := View{Status: "empty"}
	request, err := s.read("backup.request")
	if err != nil {
		return v, err
	}
	result, err := s.read("backup.result")
	if err != nil {
		return v, err
	}
	if request != "" {
		id, source, ok := strings.Cut(request, " ")
		if !ok || !idPattern.MatchString(id) || !buildPattern.MatchString(source) {
			return v, ErrConflict
		}
		v.Backup, v.Source = id, source
		v.Status = "running"
		parts := strings.Fields(result)
		if info, e := os.Stat(filepath.Join(s.Dir, "backup.request")); e == nil && now-info.ModTime().Unix() > 3600 {
			v.Status = "failed"
		}
		if len(parts) == 4 && parts[0] == id && parts[3] == source {
			at, e := strconv.ParseInt(parts[2], 10, 64)
			if e != nil || at <= 0 || at > now+60 || (parts[1] != "ok" && parts[1] != "failed") {
				return v, ErrConflict
			}
			v.Status = parts[1]
			if v.Status == "ok" {
				v.Created = at
			}
		}
	}
	job, err := s.read("update.json")
	if err != nil {
		return v, err
	}
	if job != "" {
		var j Schedule
		if json.Unmarshal([]byte(job), &j) != nil || !idPattern.MatchString(j.ID) {
			return v, ErrConflict
		}
		if j.State == "dispatching" && now-j.Started > 300 {
			j.State = "unknown"
		}
		v.Schedule = &j
	}
	ping, _ := s.read("runner.at")
	n, _ := strconv.ParseInt(ping, 10, 64)
	v.Runner = n > 0 && n <= now && now-n < 90
	return v, nil
}
func (s Store) Heartbeat(now int64) error {
	return s.put("runner.at", []byte(strconv.FormatInt(now, 10)))
}

var buildPattern = regexp.MustCompile("^[0-9a-f]{40}$")

func (s Store) StartBackup(v View, expected, source string) error {
	if !buildPattern.MatchString(source) || expected != v.Backup || v.Status == "running" || active(v.Schedule) {
		return ErrConflict
	}
	return s.put("backup.request", []byte(randomID()+" "+source+"\n"))
}
func active(j *Schedule) bool {
	return j != nil && (j.State == "scheduled" || j.State == "dispatching" || j.State == "sent" || j.State == "unknown")
}
func (s Store) write(j Schedule) error {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	return s.put("update.json", b)
}
func (s Store) Plan(v View, prev, backup, source string, target Target, now, at int64) error {
	if v.Source != source || !v.Runner || v.Status != "ok" || v.Backup != backup || v.Created <= 0 || v.Created > now ||
		at <= now || at >= target.Expires || at-v.Created > 86400 ||
		target.Image == "" || target.Build == "" || target.Build == source || source == "" ||
		(v.Schedule == nil && prev != "") || (v.Schedule != nil && (v.Schedule.ID != prev || v.Schedule.State == "dispatching" || v.Schedule.State == "sent" || v.Schedule.State == "unknown")) {
		return ErrConflict
	}
	return s.write(Schedule{ID: randomID(), At: at, Backup: backup, Source: source, Target: target, State: "scheduled"})
}
func (s Store) Cancel(v View, expected string) error {
	if v.Schedule == nil || v.Schedule.ID != expected || v.Schedule.State != "scheduled" {
		return ErrConflict
	}
	j := *v.Schedule
	j.State = "cancelled"
	return s.write(j)
}

func (s Store) Reconcile(v View, expected string) error {
	if v.Schedule == nil || v.Schedule.ID != expected || (v.Schedule.State != "unknown" && v.Schedule.State != "sent") {
		return ErrConflict
	}
	j := *v.Schedule
	j.State = "reconciled"
	return s.write(j)
}

// Reserve the exact attempt before any network write. A crash after sending
// the request is ambiguous and never triggers another deployment by itself.
func (s Store) Claim(now int64, source string, admit func(Schedule) bool) (job *Schedule, err error) {
	err = s.Lock(func() error {
		v, e := s.View(now)
		if e != nil {
			return e
		}
		j := v.Schedule
		if j == nil || j.State != "scheduled" || j.At > now {
			return nil
		}
		if v.Source != source || j.Source != source || now-j.At > 300 || now >= j.Target.Expires || j.Backup != v.Backup || v.Status != "ok" || now-v.Created > 86400 || v.Created > now || !admit(*j) {
			j.State = "blocked"
			return s.write(*j)
		}
		j.Started = now
		j.State = "dispatching"
		if e = s.write(*j); e == nil {
			job = j
		}
		return e
	})
	return
}
func (s Store) Finish(id, state string) error {
	return s.Lock(func() error {
		v, err := s.View(time.Now().Unix())
		if err != nil {
			return err
		}
		if v.Schedule == nil || v.Schedule.ID != id || v.Schedule.State != "dispatching" {
			return ErrConflict
		}
		if state != "sent" && state != "unknown" && state != "blocked" {
			return fmt.Errorf("invalid release state")
		}
		j := *v.Schedule
		j.State = state
		return s.write(j)
	})
}
