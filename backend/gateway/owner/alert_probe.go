package owner

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// One on-call channel per installation. Bound concurrent attempts and
// repeated tests per process, separately from ordinary notification delivery.
type alertProbeGate struct {
	mu   sync.Mutex
	next time.Time
}

func (g *alertProbeGate) admit(now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if now.Before(g.next) {
		return false
	}
	g.next = now.Add(30 * time.Second)
	return true
}

// A test targets only the saved primary chat. Never rotate the revision,
// replay the queue, accept client-supplied destinations or change incidents.
func (s *Service) testOperatorAlert(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	var req struct {
		Revision int64 `json:"revision"`
	}
	if !decode(c, &req) || req.Revision < 1 {
		invalid(c)
		return
	}
	if !s.alertProbe.admit(time.Now()) {
		c.Header("Retry-After", "30")
		failure(c, http.StatusTooManyRequests, "alert_test_limited")
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 7*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	// Serialize against chat replacement, pause and disconnection until the
	// single bounded send finishes. No financial or project row is locked.
	var settings, secret []byte
	err = tx.QueryRowContext(ctx, `SELECT settings,sealed FROM huetix_coss.preferences
 WHERE scope='' AND section='alerts' AND revision=$1 AND sealed IS NOT NULL FOR SHARE`, req.Revision).Scan(&settings, &secret)
	if errors.Is(err, sql.ErrNoRows) {
		failure(c, http.StatusConflict, "channel_changed")
		return
	}
	var saved workspacePrefs
	if err != nil || json.Unmarshal(settings, &saved) != nil || saved.Revision != req.Revision {
		unavailable(c)
		return
	}
	if !s.installationOwner(c) {
		return
	}
	if !sendOperatorTest(ctx, workspaceBot, s.config.Sources.Key, saved, secret) || tx.Commit() != nil {
		unavailable(c)
		return
	}
	if s.installationOwner(c) {
		success(c, http.StatusOK, gin.H{"accepted": true})
	}
}
func sendOperatorTest(ctx context.Context, client *http.Client, key []byte, saved workspacePrefs, secret []byte) bool {
	if len(key) != 32 || !saved.Enabled || saved.Paused || !saved.ChannelOptions.valid(false, saved.Chat) || !chatPattern.MatchString(saved.Chat) {
		return false
	}
	box, err := botCipher(key)
	if err != nil || len(secret) < box.Overhead() {
		return false
	}
	token, err := box.Open(nil, nil, secret, []byte(":"+saved.Chat))
	if err != nil {
		return false
	}
	return sendTopic(ctx, client, string(token), saved.Chat, saved.Topic, notificationChannelTestText(saved.Locale))
}
