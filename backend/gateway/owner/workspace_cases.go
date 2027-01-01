package owner

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/gin-gonic/gin"
)

type caseRequest struct {
	Rail     string `json:"rail"`
	Trade    string `json:"trade"`
	Hash     string `json:"hash"`
	Ordinal  uint32 `json:"ordinal"`
	Revision int64  `json:"revision"`
	Action   string `json:"action"`
	Note     string `json:"note"`
}
type caseDecision struct {
	Author string    `json:"author"`
	Closed bool      `json:"closed"`
	Note   string    `json:"note"`
	At     time.Time `json:"at"`
}

// Check the same scoped evidence as the review screen, including receipt
// position. A review decision never changes the chain fact or order status.
// These two review queries exclude paid events and any payment effect for
// the exact receipt. M0 applies receipts atomically, never in part. If split
// allocations are introduced, subtract them here under the same snapshot.
func (s *Service) caseUnallocated(ctx context.Context, project string, r caseRequest) (string, error) {
	if r.Rail == "ton" {
		result, err := s.loadTONPaymentReview(ctx, project, s.config.Username, r.Trade)
		if err != nil {
			return "", err
		}
		for _, item := range result.Items {
			if item.TradeID == r.Trade && item.TxHash == r.Hash && r.Ordinal == 0 {
				return balanceDecimal(item.ObservedRaw, item.AssetDecimals), nil
			}
		}
	} else if r.Rail == "bsc_linked" {
		result, err := s.loadBSCUSDTPaymentReview(ctx, project, s.config.Username, r.Hash)
		if err != nil {
			return "", err
		}
		for _, item := range result.Items {
			if item.TxHash == r.Hash && item.TradeID == r.Trade && item.LogOrdinal == r.Ordinal {
				return balanceDecimal(item.ObservedRaw, item.AssetDecimals), nil
			}
		}
	}
	return "", nil
}

func (s *Service) caseJournal(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	var req caseRequest
	if !decode(c, &req) || !contactTrade.MatchString(req.Trade) || !oneOf(req.Rail, "ton", "bsc_linked") || len(req.Hash) > 66 || !oneOf(req.Action, "read", "close", "open", "comment") || req.Action != "read" && !displayText(req.Note, 500) {
		invalid(c)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 6*time.Second)
	defer cancel()
	project := c.Param("project_id")
	remaining, err := s.caseUnallocated(ctx, project, req)
	if err != nil {
		unavailable(c)
		return
	}
	if remaining == "" {
		missing(c)
		return
	}
	digest := sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%s/%d", req.Rail, req.Trade, req.Hash, req.Ordinal)))
	section := "case/" + hex.EncodeToString(digest[:])
	var version int64
	var raw []byte
	entries := []caseDecision{}
	err = s.db.QueryRowContext(ctx, `SELECT revision,settings FROM huetix_coss.preferences WHERE scope=$1 AND section=$2`, project, section).Scan(&version, &raw)
	if !errors.Is(err, sql.ErrNoRows) && (err != nil || json.Unmarshal(raw, &entries) != nil || version != int64(len(entries))) {
		unavailable(c)
		return
	}
	if req.Action != "read" {
		if req.Revision != version || version >= 100 {
			failure(c, 409, "case_changed")
			return
		}
		closed := len(entries) > 0 && entries[len(entries)-1].Closed
		if req.Action == "open" && !closed || req.Action != "open" && closed {
			invalid(c)
			return
		}
		if req.Action != "comment" {
			closed = req.Action == "close"
		}
		entries = append(entries, caseDecision{s.config.Username, closed, req.Note, time.Now().UTC()})
		raw, err = json.Marshal(entries)
		if err != nil {
			unavailable(c)
			return
		}
		tx, ok := s.beginProjectWrite(c)
		if !ok {
			return
		}
		defer tx.Rollback()
		err = tx.QueryRowContext(ctx, `INSERT INTO huetix_coss.preferences(scope,section,revision,settings) VALUES($1,$2,$3,$4)
 ON CONFLICT(scope,section) DO UPDATE SET revision=excluded.revision,settings=excluded.settings,changed_at=clock_timestamp()
 WHERE preferences.revision=excluded.revision-1 RETURNING revision`, project, section, version+1, string(raw)).Scan(&version)
		if errors.Is(err, sql.ErrNoRows) {
			failure(c, 409, "case_changed")
			return
		}
		if err != nil {
			unavailable(c)
			return
		}
		if !s.commitSetupWrite(c, tx) {
			return
		}
	}
	if s.workspaceAccess(c) {
		success(c, 200, gin.H{"revision": version, "entries": entries, "unallocated": remaining})
	}
}
