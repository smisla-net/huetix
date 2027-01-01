package owner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
)

// A grant is valid only for the command bot configuration reviewed by the owner.
// Its independent revision avoids resetting notification delivery or the bot cursor.
type commandMember struct {
	ID     string `json:"id"`
	Orders bool   `json:"orders"`
	Stats  bool   `json:"stats"`
	Links  bool   `json:"links"`
}
type commandRoster struct {
	Channel  int64           `json:"channel"`
	Revision int64           `json:"revision"`
	Members  []commandMember `json:"members"`
}

func (m commandMember) valid(p workspacePrefs) bool {
	n, err := strconv.ParseInt(m.ID, 10, 64)
	return err == nil && n > 0 && n < 1<<52 && strconv.FormatInt(n, 10) == m.ID && m.ID != p.Chat && (!m.Links || p.Links)
}
func commandAccess(ctx context.Context, db *sql.DB, scope string, p workspacePrefs) (commandRoster, time.Time, error) {
	var raw []byte
	var at time.Time
	var revision int64
	var r commandRoster
	err := db.QueryRowContext(ctx, `SELECT revision,settings,changed_at FROM huetix_coss.preferences WHERE scope=$1 AND section='command-access-v1'`, scope).Scan(&revision, &raw, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return commandRoster{Channel: p.Revision, Members: []commandMember{}}, at, nil
	}
	if err != nil || json.Unmarshal(raw, &r) != nil || r.Revision != revision || r.Members == nil || len(r.Members) > 500 {
		return r, at, errors.New("invalid command roster")
	}
	if r.Channel != p.Revision {
		r.Channel = p.Revision
		r.Members = []commandMember{}
	}
	seen := map[string]bool{}
	for _, m := range r.Members {
		if !m.valid(p) || seen[m.ID] {
			return r, at, errors.New("invalid command grant")
		}
		seen[m.ID] = true
	}
	return r, at, nil
}
func (s *Service) commandStaff(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	scope := c.Param("project_id")
	ctx := c.Request.Context()
	p, _, err := readPrefs(ctx, s.db, scope, "telegram")
	if err != nil {
		unavailable(c)
		return
	}
	if !p.Enabled || !p.Commands || p.Paused {
		failure(c, 409, "telegram.inactive")
		return
	}
	r, _, err := commandAccess(ctx, s.db, scope, p)
	if err != nil {
		unavailable(c)
		return
	}
	reply := func() {
		if s.config.InvoiceOnlyCheckout {
			for i := range r.Members {
				r.Members[i].Links = false
			}
		}
		success(c, 200, r)
	}
	if c.Request.Method == "GET" {
		reply()
		return
	}
	var in struct {
		Channel  int64         `json:"channel"`
		Revision int64         `json:"revision"`
		Member   commandMember `json:"member"`
		Revoke   bool          `json:"revoke"`
	}
	if !decodeBounded(c, &in, 2048) || (in.Member.Links && s.config.InvoiceOnlyCheckout) || !in.Member.valid(p) || in.Revoke == (in.Member.Orders || in.Member.Stats || in.Member.Links) {
		invalid(c)
		return
	}
	conflict := func() { failure(c, 409, "telegram.access_changed") }
	if in.Channel != p.Revision || in.Revision != r.Revision {
		conflict()
		return
	}
	if !r.apply(in.Member, in.Revoke) {
		invalid(c)
		return
	}
	r.Revision++
	raw, err := json.Marshal(r)
	if err != nil {
		unavailable(c)
		return
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	var version int64
	err = tx.QueryRowContext(ctx, `WITH current_bot AS (
 SELECT scope FROM huetix_coss.preferences WHERE scope=$1 AND section='telegram' AND revision=$2 AND sealed IS NOT NULL FOR SHARE)
 INSERT INTO huetix_coss.preferences(scope,section,revision,settings)
 SELECT scope,'command-access-v1',$3,$4 FROM current_bot
 ON CONFLICT(scope,section) DO UPDATE SET revision=excluded.revision,settings=excluded.settings,changed_at=clock_timestamp()
 WHERE preferences.revision=excluded.revision-1 RETURNING revision`, scope, p.Revision, r.Revision, string(raw)).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		conflict()
		return
	}
	if err != nil {
		unavailable(c)
		return
	}
	if s.commitSetupWrite(c, tx) {
		reply()
	}
}

func (m commandMember) allows(command string) bool {
	switch command {
	case "/orders":
		return m.Orders
	case "/stats":
		return m.Stats
	case "/link":
		return m.Links
	case "/start", "/help":
		return m.Orders || m.Stats || m.Links
	}
	return false
}

// Keep revoked entries visible until the roster fills. Only a disabled entry
// may be reused for a different ID. Never evict a live grant.
func (r *commandRoster) apply(m commandMember, revoke bool) bool {
	slot := -1
	for i, old := range r.Members {
		if old.ID == m.ID {
			r.Members[i] = m
			return true
		}
		if slot < 0 && !old.allows("/help") {
			slot = i
		}
	}
	if revoke {
		return false
	}
	if len(r.Members) < 500 {
		r.Members = append(r.Members, m)
		return true
	}
	if slot < 0 {
		return false
	}
	r.Members[slot] = m
	return true
}
