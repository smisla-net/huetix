package owner

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/networksettings"
)

type IssuanceObservation struct {
	Cursor    *uint64    `json:"cursor"`
	Tip       *uint64    `json:"tip"`
	CheckedAt *time.Time `json:"checked_at"`
}

type issuanceChange struct {
	Network  string          `json:"network"`
	Action   string          `json:"action"`
	Revision *int64          `json:"revision"`
	Enabled  json.RawMessage `json:"enabled"`
}

func decodeIssuanceMethods(raw json.RawMessage) (map[string]bool, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	t, err := d.Token()
	if err != nil || t != json.Delim('{') {
		return nil, false
	}
	values := make(map[string]bool, 3)
	for d.More() {
		key, err := d.Token()
		field, ok := key.(string)
		if err != nil || !ok || len(values) >= 3 {
			return nil, false
		}
		if _, duplicate := values[field]; duplicate {
			return nil, false
		}
		var value *bool
		if d.Decode(&value) != nil || value == nil {
			return nil, false
		}
		values[field] = *value
	}
	if _, err := d.Token(); err != nil {
		return nil, false
	}
	return values, d.Decode(new(any)) == io.EOF
}

func (s *Service) workspaceIssuance(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	var req issuanceChange
	if !decode(c, &req) || !networksettings.IsIssuanceNetwork(req.Network) {
		invalid(c)
		return
	}
	switch req.Action {
	case "read":
		if req.Revision != nil || len(req.Enabled) != 0 {
			invalid(c)
			return
		}
		policy, err := networksettings.ReadIssuance(c.Request.Context(), s.db, req.Network)
		if err != nil {
			sourceError(c, err)
			return
		}
		s.writeIssuance(c, policy)
	case "save":
		values, ok := decodeIssuanceMethods(req.Enabled)
		if !ok || req.Revision == nil {
			invalid(c)
			return
		}
		s.saveIssuance(c, req.Network, *req.Revision, values)
	default:
		invalid(c)
	}
}

func (s *Service) saveIssuance(c *gin.Context, network string, revision int64, values map[string]bool) {
	ctx := c.Request.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	policy, err := networksettings.SaveIssuance(ctx, tx, network, revision, values)
	if err != nil {
		sourceError(c, err)
		return
	}
	if s.commitSetupWrite(c, tx) {
		s.writeIssuance(c, policy)
	}
}

func (s *Service) writeIssuance(c *gin.Context, policy networksettings.Issuance) {
	var observation IssuanceObservation
	if observe := s.config.Sources.IssuanceObservation; observe != nil {
		observation = observe(policy.Network)
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 750*time.Millisecond)
	defer cancel()
	webhooks := networksettings.IssuanceWebhooks(ctx, s.db, s.config.Username, policy.Network)
	if s.installationOwner(c) {
		success(c, http.StatusOK, struct {
			networksettings.Issuance
			IssuanceObservation
			Webhooks string `json:"webhooks"`
		}{policy, observation, webhooks})
	}
}
