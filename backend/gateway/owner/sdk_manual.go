package owner

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
)

//go:embed sdk_manual_rules.sql
var WorkspaceManualFiatSchema string

var sdkManualRate = regexp.MustCompile(`^(0|[1-9][0-9]{0,28})([.][0-9]{1,18})?$`)

const sdkV1Path = "/api/merchant/v1/order"
const sdkV2Path = "/api/merchant/v2/order"

func sdkOrderPath(version string) (string, bool) {
	switch version {
	case "", "v1":
		return sdkV1Path, true
	case "v2":
		return sdkV2Path, true
	default:
		return "", false
	}
}

func validSDKManualOrder(data sdkMerchantResponse) bool {
	return data.Data.Method == fiatamount.BSCUSDTMethod &&
		(data.Data.CallbackProfile == "huetix-paid-v3" ||
			data.Data.Fiat == "RUB" && data.Data.CallbackProfile == "huetix-paid-v2")
}

func (s *Service) sdkManual(c *gin.Context) {
	if !s.workspaceAccess(c) {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	project := c.Param("project_id")
	fiat := c.Param("fiat")
	if c.Request.Method == http.MethodPost {
		var in struct {
			Fiat           string `json:"fiat"`
			Rate           string `json:"rate"`
			Hours          int    `json:"hours"`
			Confirm        bool   `json:"confirm"`
			SigningVersion int64  `json:"signing_version"`
		}
		if !decodeBounded(c, &in, 1024) || !in.Confirm || in.Hours < 0 || in.Hours > 24 ||
			(in.Hours == 0 && in.Rate != "") || (in.Hours > 0 && (!sdkManualRate.MatchString(in.Rate) || in.SigningVersion <= 0)) ||
			in.Fiat != fiat || !sdkFiat(in.Fiat) {
			invalid(c)
			return
		}
		fiat = in.Fiat
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			unavailable(c)
			return
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			unavailable(c)
			return
		}
		defer tx.Rollback()
		var published bool
		if err = tx.QueryRowContext(ctx, `SELECT huetix_coss.publish_manual_fiat_rule($1,$2,$3,$4,$5,$6,$7,$8)`,
			s.config.Username, project, fiat, s.config.CheckoutOrigin, hex.EncodeToString(nonce[:]), in.Rate, in.Hours, in.SigningVersion).Scan(&published); err != nil {
			unavailable(c)
			return
		}
		if !published {
			failure(c, http.StatusConflict, "sdk.manual_policy_unavailable")
			return
		}
		if !s.commitSetupWrite(c, tx) {
			return
		}
	}
	if !sdkFiat(fiat) {
		invalid(c)
		return
	}
	var current, saved sql.NullInt64
	var ttl sql.NullTime
	var quote sql.NullString
	var allowed sql.NullBool
	err := s.db.QueryRowContext(ctx, `SELECT p.callback_version,r.rate,r.expires_at,r.signing_version,r.active
 FROM huetix_m0.projects p LEFT JOIN LATERAL huetix_coss.manual_fiat_rule($1,$2,$3) r ON true
 WHERE (p.owner_username,p.id)=($1,$2)`, s.config.Username, project, fiat).Scan(&current, &quote, &ttl, &saved, &allowed)
	if errors.Is(err, sql.ErrNoRows) {
		missing(c)
		return
	}
	if err != nil {
		unavailable(c)
		return
	}
	if !s.workspaceAccess(c) {
		return
	}
	out := gin.H{"fiat": fiat, "active": allowed.Bool, "current_signing_version": current.Int64}
	if quote.Valid && ttl.Valid && saved.Valid {
		out["rate"], out["expires_at"], out["signing_version"] = quote.String, ttl.Time.UTC(), saved.Int64
	}
	success(c, http.StatusOK, out)
}

func sdkFiat(fiat string) bool {
	_, ok := fiatamount.LookupManualDenominationV2(fiatamount.Currency(fiat))
	return ok
}

// VerifyWorkspaceManualFiat checks the separate install routines and the qualified
// runtime's effective EXECUTE grants. It never enables issuance itself.
func VerifyWorkspaceManualFiat(ctx context.Context, db *sql.DB) error {
	const check = `SELECT count(*)=2 AND bool_and(p.prosecdef AND p.proowner='huetix_migrate'::regrole
	   AND has_function_privilege('huetix_runtime',p.oid,'EXECUTE')
	   AND NOT has_function_privilege('huetix_runtime',p.oid,'EXECUTE WITH GRANT OPTION')
	   AND NOT EXISTS (SELECT FROM aclexplode(p.proacl) a WHERE a.grantee=0))
	 FROM pg_catalog.pg_proc p WHERE p.oid IN (
	   to_regprocedure('huetix_coss.manual_fiat_rule(text,text,text)'),
	   to_regprocedure('huetix_coss.publish_manual_fiat_rule(text,text,text,text,text,text,integer,bigint)'))`
	var verified bool
	if db.QueryRowContext(ctx, check).Scan(&verified) != nil || !verified {
		return errors.New("Workspace manual fiat rule capability unavailable")
	}
	return nil
}
