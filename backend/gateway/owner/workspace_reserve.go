package owner

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/networksettings"
	"net/http"
)

func (s *Service) reserve(c *gin.Context) {
	if !s.installationOwner(c) {
		return
	}
	ctx := c.Request.Context()
	if c.Request.Method == http.MethodGet {
		rows, err := s.db.QueryContext(ctx, `SELECT scope,revision,sealed IS NOT NULL FROM huetix_coss.preferences WHERE section='reserve'`)
		if err != nil {
			unavailable(c)
			return
		}
		defer rows.Close()
		data := gin.H{}
		for rows.Next() {
			var name string
			var rev int64
			var ok bool
			if rows.Scan(&name, &rev, &ok) != nil {
				unavailable(c)
				return
			}
			data[name] = gin.H{"revision": rev, "configured": ok}
		}
		if rows.Err() != nil {
			unavailable(c)
			return
		}
		rows.Close()
		if s.installationOwner(c) {
			success(c, 200, data)
		}
		return
	}
	var req struct {
		Network  string `json:"network"`
		Action   string `json:"action"`
		Value    string `json:"value"`
		Revision int64  `json:"revision"`
		Active   int64  `json:"active"`
	}
	if !decode(c, &req) || !oneOf(req.Network, "bsc", "ethereum", "tron", "ton") || req.Revision < 0 || req.Revision >= 9007199254740991 || !oneOf(req.Action, "save", "activate", "clear", "check") {
		invalid(c)
		return
	}
	mac := hmac.New(sha256.New, s.config.Sources.Key)
	mac.Write([]byte("Huetix network reserve v1"))
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		unavailable(c)
		return
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		unavailable(c)
		return
	}
	aad := func(v int64) []byte { return []byte(fmt.Sprintf("%s/%d", req.Network, v)) }
	var sealed []byte
	var prepared PreparedNetworkSource
	switch req.Action {
	case "save":
		if !networksettings.Valid(req.Network, req.Value) {
			invalid(c)
			return
		}
		sealed = box.Seal(nil, nil, []byte(req.Value), aad(req.Revision+1))
	case "activate", "check":
		if req.Active < 0 || req.Active >= 9007199254740991 {
			invalid(c)
			return
		}
		var previous []byte
		if s.db.QueryRowContext(ctx, `SELECT sealed FROM huetix_coss.preferences WHERE scope=$1 AND section='reserve' AND revision=$2`, req.Network, req.Revision).Scan(&previous) != nil || len(previous) < box.Overhead() {
			invalid(c)
			return
		}
		raw, err := box.Open(nil, nil, previous, aad(req.Revision))
		if err != nil || !networksettings.Valid(req.Network, string(raw)) {
			unavailable(c)
			return
		}
		req.Value = string(raw)
		if req.Action == "check" {
			if s.config.Sources.CheckReserve == nil || req.Value == "" {
				unavailable(c)
				return
			}
			if err := s.config.Sources.CheckReserve(ctx, req.Network, req.Value); err != nil {
				sourceError(c, err)
				return
			}
			var current bool
			if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_coss.preferences WHERE scope=$1 AND section='reserve' AND revision=$2 AND sealed IS NOT NULL)`, req.Network, req.Revision).Scan(&current); err != nil {
				unavailable(c)
				return
			}
			if !current {
				sourceError(c, networksettings.ErrConflict)
				return
			}
			if s.installationOwner(c) {
				success(c, 200, gin.H{"revision": req.Revision, "configured": true, "reachable": true})
			}
			return
		}
		prepared, err = s.config.Sources.Prepare(ctx, req.Network, req.Value, req.Active)
		if err != nil {
			sourceError(c, err)
			return
		}
		defer prepared.Resume()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	var rev int64
	err = tx.QueryRowContext(ctx, `INSERT INTO huetix_coss.preferences(scope,section,revision,settings,sealed)
 SELECT $1,'reserve',$2,'{}'::jsonb,$3 WHERE $2::bigint=1 OR EXISTS(SELECT FROM huetix_coss.preferences WHERE scope=$1 AND section='reserve')
 ON CONFLICT(scope,section) DO UPDATE SET revision=excluded.revision,sealed=excluded.sealed,changed_at=clock_timestamp()
 WHERE preferences.revision=excluded.revision-1 RETURNING revision`, req.Network, req.Revision+1, sealed).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		sourceError(c, networksettings.ErrConflict)
		return
	}
	if err != nil {
		unavailable(c)
		return
	}
	if req.Action == "activate" {
		if err = prepared.Save(ctx, tx); err != nil {
			sourceError(c, err)
			return
		}
	}
	if s.commitSetupWrite(c, tx) {
		success(c, 200, gin.H{"revision": rev, "configured": sealed != nil})
	}
}
