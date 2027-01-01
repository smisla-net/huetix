package ethnative

import (
	"context"
	"encoding/json"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

// CurrentDelegation qualifies only the current numbered native receiver
// snapshot. It never authenticates a past payment; that requires the
// transaction's exact prestate and receipt via ProveDelegatedTransfer.
func (c *Client) CurrentDelegation(ctx context.Context, receiver string, latest ethsource.Header) (string, error) {
	addr, ok := ordinaryAddress(receiver)
	age := time.Now().Unix() - latest.Time
	if !ok || addr != receiver || latest.Height <= 0 || age > 60 || age < -5 {
		return "", ethsource.ErrEvidence
	}
	out, e := c.request(ctx, []call{rpc(1, "eth_getCode", addr, numeric(latest.Height))}, 8<<10)
	if e != nil {
		return "", e
	}
	var code string
	if json.Unmarshal(out[0], &code) != nil || !canonicalData(code) {
		return "", evidence("current delegation code")
	}
	again, e := c.Header(ctx, latest.Height)
	if e != nil {
		return "", e
	}
	if again != latest {
		return "", evidence("current delegation header changed")
	}
	if age := time.Now().Unix() - latest.Time; age > 60 || age < -5 {
		return "", evidence("current delegation snapshot expired during check")
	}
	if !delegationCode(code) {
		return "", nil
	}
	return code, nil
}

// DelegatedProofControl is a documented known positive at a neutral address.
// No merchant's secret key, account, or synthetic signed order is involved.
type DelegatedProofControl struct {
	Anchor                              ethsource.Header
	TxID, Recipient, PinnedCode, RawWei string
}

// QualifyDelegatedSource goes beyond checking chain ID or API health. The
// same one-block control must be discovered by the canonical block source
// and actually proven by the configured, separately scoped trace reader.
func QualifyDelegatedSource(ctx context.Context, discovery, trace *Client, ctl DelegatedProofControl) error {
	_, ok := hash(ctl.TxID)
	if discovery == nil || trace == nil || !ok || !delegationCode(ctl.PinnedCode) || ctl.RawWei == "" {
		return ethsource.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	h, e := discovery.Heads(ctx)
	if e != nil {
		return e
	}
	now := time.Now().Unix()
	if h.Finalized.Time < now-1800 || h.Finalized.Time > now+5 {
		return evidence("delegated discovery source stale")
	}
	r, e := discovery.DiscoverDelegated(ctx, h.Finalized, ctl.Anchor, ctl.Anchor.Height+1, []string{ctl.Recipient})
	if e != nil {
		return e
	}
	for _, ev := range r.Candidates {
		if ev.TxHash != ctl.TxID {
			continue
		}
		if ev.Raw != ctl.RawWei || ev.To != ctl.Recipient {
			return evidence("delegated control identity or amount")
		}
		net, e := trace.ProveDelegatedTransfer(ctx, h.Finalized, ev, ctl.PinnedCode)
		if e != nil {
			return e
		}
		if net == nil {
			return evidence("delegated control has no exact receiving balance proof")
		}
		return nil
	}
	return evidence("delegated positive control missing")
}
