package gateway

import (
	"context"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/ethrail"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
	"github.com/smisla-net/huetix/backend/gateway/orderhttp"
)

const nativePreviewOrdersSQL = `SELECT o.project_id,o.trade_id,o.method,o.eth_recipient_hex,trunc(o.payable_raw)::text,o.created_at,o.expires_at,o.eth_start_height
 FROM huetix_m0.orders o JOIN huetix_m0.eth_scan_watch w ON w.method=o.method AND w.recipient_hex=o.eth_recipient_hex
 WHERE o.eth_typed AND o.method='ethereum.eth' AND o.status IN ('waiting','expired') AND o.expires_at>now()-interval '30 minutes'
 AND NOT w.held AND w.checked_epoch<>'' AND w.checked_epoch=$1 AND w.native_code_epoch=$1
 AND w.native_code_checked_at BETWEEN now()-interval '60 seconds' AND now()+interval '5 seconds'` + previewEligible

type ethNativePreviewSnapshot struct {
	ethPreviewSnapshot
	epoch string
}

func (rt *ethRuntime) confirmingNativePreview(o orderhttp.TRONInvoice) bool {
	s := rt.nativeBuyerPreview.last.Load()
	if s == nil {
		return false
	}
	epoch := rt.tokenEpoch(ethrail.Native)
	return epoch != "" && s.epoch == epoch && s.confirming(o)
}

type nativeBuyerSource interface {
	BuyerHeads(context.Context) (ethsource.Heads, error)
	Header(context.Context, int64) (ethsource.Header, error)
	BuyerBlock(context.Context, ethsource.Header, []string) ([]ethnative.BuyerTransfer, error)
}

// The progress here is only a UI optimization. It is never persisted or
// transferred to the finalized scanner. Dropped coverage can miss a banner,
// never create a claim about an unseen transfer or change payment processing.
type nativeBuyerPass struct {
	epoch  string
	last   int64
	debits []time.Time
	hits   map[ethPreviewKey]ethsource.Header
}

func (st *nativeBuyerPass) budget(now time.Time) bool {
	i := 0
	for i < len(st.debits) && now.Sub(st.debits[i]) >= 10*time.Minute {
		i++
	}
	st.debits = st.debits[i:]
	return len(st.debits) < 40 // one <=1MiB fetch/pass; at most 40 full-block attempts/10 min
}

func (rt *ethRuntime) nativePreviewOnce(ctx context.Context, st *nativeBuyerPass) (err error) {
	var snap *ethNativePreviewSnapshot
	defer func() {
		rt.nativeBuyerPreview.last.Store(snap)
		if snap == nil {
			st.hits = nil
		}
	}()
	if !rt.cfg.Native || !rt.cfg.NativeBuyerPreview {
		return nil
	}
	src, ok := rt.nativeSource.(nativeBuyerSource)
	if !ok {
		return nil
	}
	epoch := rt.tokenEpoch(ethrail.Native)
	if st.epoch != epoch {
		// Canonical re-pinning alone cannot carry an old generation's
		// positive payment hint into a newly qualified source cohort.
		st.epoch = epoch
		st.hits = nil
	}
	if epoch == "" {
		st.last = 0
		return nil
	}
	cs, e := rt.readPreviewCandidates(ctx, nativePreviewOrdersSQL, epoch)
	if e != nil || len(cs) == 0 || len(cs) > 64 {
		st.last = 0
		return e
	}
	heads, e := src.BuyerHeads(ctx)
	if e != nil {
		return e
	}
	now := time.Now()
	head, final := heads.Latest, heads.Finalized
	if head.Time < now.Unix()-60 || head.Time > now.Unix()+5 || final.Time < now.Unix()-1800 || final.Time > now.Unix()+5 {
		return ethsource.ErrEvidence
	}
	floor := cs[0].fence
	addrs := map[string]bool{}
	active := map[ethPreviewKey]bool{}
	var recips []string
	for _, c := range cs {
		floor = min(floor, c.fence)
		k := c.key
		active[k] = true
		if !addrs[k.recipient] {
			recips = append(recips, k.recipient)
			addrs[k.recipient] = true
		}
	}
	pins := map[ethsource.Header]bool{}
	hits := map[ethPreviewKey]ethsource.Header{}
	for k, h := range st.hits {
		if active[k] && h.Height > final.Height && h.Height <= head.Height {
			if _, ok := pins[h]; !ok {
				if len(pins) >= 4 {
					return ethsource.ErrRangeLimit
				}
				actual, e := src.Header(ctx, h.Height)
				if e != nil {
					return e
				}
				pins[h] = actual == h
			}
			if pins[h] {
				hits[k] = h
			}
		}
	}
	// Fresh start: inspect just behind head, then one new block per tick.
	// Lag/rate limits skip old UI coverage; old financial obligations still
	// use the *other* scanner's original durable cursor.
	next := nextNativeBuyerHeight(st.last, floor, final.Height, head.Height)
	if next <= head.Height && st.budget(now) {
		h := head
		if next != head.Height {
			h, e = src.Header(ctx, next)
			if e != nil {
				return e
			}
		}
		if h.Time <= final.Time || h.Time > head.Time || h.Height < head.Height && h.Time == head.Time {
			return ethsource.ErrEvidence
		}
		st.debits = append(st.debits, now)
		obs, e := src.BuyerBlock(ctx, h, recips)
		if e != nil {
			return e
		}
		for _, v := range obs {
			for _, c := range cs {
				k := c.key
				at := time.Unix(h.Time, 0).UnixMilli()
				if c.fence < h.Height && k.recipient == v.Recipient && k.raw == v.Raw && at >= k.created && at < k.expires {
					hits[k] = h
				}
			}
		}
		st.last = next
	}
	// Canonical tip is checked after all historical evidence/receipt reads.
	if len(hits) > 0 {
		// The boundary may have advanced during the full-block/receipt reads.
		// A slow settlement worker is not a network confirmation delay.
		newHeads, e := src.BuyerHeads(ctx)
		if e != nil {
			return e
		}
		f := newHeads.Finalized
		if f.Height < final.Height || f.Height == final.Height && f != final || f.Height > final.Height && f.Time <= final.Time || newHeads.Latest.Height < head.Height || newHeads.Latest.Height == head.Height && newHeads.Latest != head {
			return ethsource.ErrEvidence
		}
		for k, h := range hits {
			if h.Height <= f.Height {
				delete(hits, k)
			} else if h.Time <= f.Time {
				// A higher, still-unfinalized block must be strictly newer
				// than the newly sampled finalized block, also for cached hits.
				return ethsource.ErrEvidence
			}
		}
		pin, e := src.Header(ctx, head.Height)
		if e != nil {
			return e
		}
		if pin != head {
			return ethsource.ErrEvidence
		}
	}
	matched := map[ethPreviewKey]bool{}
	for k := range hits {
		matched[k] = true
	}
	st.hits = hits
	// Publish the epoch that authorized these candidates, not the
	// current one: revoked reads can complete after requalification.
	snap = &ethNativePreviewSnapshot{ethPreviewSnapshot{time.Now(), matched}, epoch}
	return nil
}

// A new or lagging optional reader may miss intermediate blocks by design.
// Returning head+1 means "already checked", never "found".
func nextNativeBuyerHeight(last, floor, final, head int64) int64 {
	if last > 0 && last <= head {
		return max(floor+1, final+1, head-3, last+1)
	}
	return max(floor+1, final+1, head-1)
}
func (rt *ethRuntime) runNativeBuyerPreview(ctx context.Context) {
	var st nativeBuyerPass
	defer rt.nativeBuyerPreview.last.Store(nil)
	for ctx.Err() == nil {
		p, cancel := context.WithTimeout(ctx, 8*time.Second)
		e := rt.nativePreviewOnce(p, &st)
		cancel()
		delay := 8 * time.Second
		if e != nil {
			delay = max(30*time.Second, ethnative.RetryAfter(e))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
