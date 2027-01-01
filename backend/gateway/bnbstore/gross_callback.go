package bnbstore

import (
	"context"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
)

// The joined shared row is an eligibility check, never a BNB signing row.
const grossCallbackJoins = `
	JOIN huetix_m0.bnb_gross_pilot g ON (g.project_id,g.recipient)=(p.id,p.current_address)
	JOIN huetix_m0.callback_versions frozen_cb ON (frozen_cb.project_id,frozen_cb.version)=(g.project_id,g.callback_version)
	JOIN huetix_m0.callback_versions shared_cb ON (shared_cb.project_id,shared_cb.version)=(p.id,p.callback_version)`

// Equality is necessary, not proof of lineage: the operator must establish
// the actual USDC opt-in before provisioning this one successor. Never infer
// a version or fall back to the original pointer with a successor configured.
const grossCallbackPredicate = `
	g.singleton AND (g.project_id,g.recipient,g.callback_version,g.source_digest)=($1,$2,$3,$4)
	AND (g.profile,g.callback_profile)=($7,$8)
	AND convert_to(frozen_cb.destination,'UTF8')=convert_to($5,'UTF8')
	AND encode(sha256(convert_to(frozen_cb.signing_key,'UTF8')),'hex')=$6
	AND (($9::bigint=0 AND p.callback_version=g.callback_version)
	 OR ($9::bigint>g.callback_version AND p.callback_version=$9
	  AND frozen_cb.bsc_usdc_profile IS NULL AND shared_cb.bsc_usdc_profile='epusdt-bsc-usdc-v1'
	  AND convert_to(shared_cb.ton_profile,'UTF8') IS NOT DISTINCT FROM convert_to(frozen_cb.ton_profile,'UTF8')
	  AND convert_to(shared_cb.destination,'UTF8')=convert_to(frozen_cb.destination,'UTF8')
	  AND convert_to(shared_cb.signing_key,'UTF8')=convert_to(frozen_cb.signing_key,'UTF8')))`

func grossCallbackArgs(p GrossPilot) []any {
	return []any{p.Project, p.Recipient, p.CallbackVersion, p.SourceDigest, p.Destination, p.KeyDigest,
		bnbsource.GrossDirectProfile, NativeCallbackProfile, p.USDCSuccessorCallbackVersion}
}

// GrossCallbackCompatible reads the existing admitted scope. It is not
// proof of receiver availability or authority to allocate an invoice.
func (s Store) GrossCallbackCompatible(ctx context.Context, p GrossPilot) (bool, error) {
	if s.DB == nil || !p.Validate() {
		return false, ErrInvalid
	}
	var yes bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM huetix_m0.projects p
		`+grossCallbackJoins+` WHERE `+grossCallbackPredicate+`)`, grossCallbackArgs(p)...).Scan(&yes)
	return yes, err
}

// GrossIssuanceReady reads the same binding and the exact durable frontier in
// one snapshot. The observer supplies a fresh, process-local key separately.
func (s Store) GrossIssuanceReady(ctx context.Context, p GrossPilot, key GrossIssueKey) (bool, error) {
	if s.DB == nil || !p.Validate() || key.Project != p.Project || key.Recipient != p.Recipient {
		return false, ErrInvalid
	}
	var yes bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(
	 SELECT FROM huetix_m0.projects p
	 JOIN huetix_m0.bnb_watch w ON (w.project_id,w.recipient)=(p.id,p.current_address)
	 JOIN huetix_m0.bnb_issuance_readiness r USING(project_id,recipient)
	 JOIN huetix_m0.bnb_scan_state s ON s.singleton
	 `+grossCallbackJoins+` WHERE `+grossCallbackPredicate+`
	 AND r.state='ready' AND s.held_hash IS NULL AND NOT s.probe_checking
	 AND r.probe_ticket=s.probe_ticket
	 AND (s.accepted_height,s.accepted_hash,s.accepted_time)=(s.height,s.block_hash,s.block_time)
	 AND (r.height,r.block_hash,r.block_time,r.watch_generation)=(s.height,s.block_hash,s.block_time,s.watch_generation)
	 AND s.last_generation=s.watch_generation AND s.height>=w.start_height
	 AND (s.probe_ticket,s.height,s.block_hash,s.block_time,s.watch_generation)=($10,$11,$12,$13,$14)
	 AND r.checked_at BETWEEN clock_timestamp()-($15::bigint*interval '1 second') AND clock_timestamp()
	 AND s.block_time BETWEEN extract(epoch FROM clock_timestamp())-$15::bigint AND extract(epoch FROM clock_timestamp()))`,
		append(grossCallbackArgs(p), key.Ticket, key.Height, key.Hash, key.BlockTime, key.Generation,
			int64(GrossProofLifetime/time.Second))...).Scan(&yes)
	return yes, err
}
