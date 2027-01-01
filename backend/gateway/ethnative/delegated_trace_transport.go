package ethnative

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

const (
	maxDelegatedTraceBody = 128 << 10
	maxDelegatedDirectGas = 100_000
	maxDelegatedProofTime = 18 * time.Second
)

// ErrDelegatedReceiptReverted is a terminal nonpayment only after the
// successful validation of the receipt's transaction and block identity. It
// does not represent a transport failure or a completed trace.
var ErrDelegatedReceiptReverted = errors.New("canonical delegated transfer reverted")

// ErrDelegatedFeeRecipient reports that the canonical beneficiary is the
// receiving address. A transaction-level balance diff would include fees and
// cannot safely settle this profile.
var ErrDelegatedFeeRecipient = errors.New("delegated receiver is the canonical block beneficiary")

// DelegatedNetCredit holds only normalized recipient evidence, not the raw
// trace or unrelated accounts. It is sufficient for the queue to persist the
// accounting delta alongside the immutable transaction it already owns.
type DelegatedNetCredit struct {
	PreWei, PostWei string
	GasUsed         int64
}

type delegatedTraceRead struct {
	raw json.RawMessage
	gas int64
}

// ProveDelegatedTransfer joins the bounded receipt and trace with exact
// transaction-scoped receiver evidence. The caller must qualify the provider,
// and supply an immutable discovery candidate whose full signed-direct shape
// has passed DiscoverDelegated. A plain-lane Unsupported event is not eligible.
// A nil result and nil error is conclusive outside-profile evidence. The typed
// ErrDelegatedReceiptReverted and ErrDelegatedFeeRecipient are terminal
// nonpayments for this profile. Any other error is retry.
func (c *Client) ProveDelegatedTransfer(ctx context.Context, observedFinal ethsource.Header, ev Event, pinnedCode string) (*DelegatedNetCredit, error) {
	if !delegationCode(pinnedCode) {
		return nil, ethsource.ErrInvalid
	}
	observed, err := c.delegatedStateDiff(ctx, observedFinal, ev)
	if err != nil {
		return nil, err
	}
	balances, err := parseDelegatedNetCredit(observed.raw, ev.To, pinnedCode, ev.Raw)
	if err != nil || balances == nil {
		return nil, err
	}
	return &DelegatedNetCredit{PreWei: balances.before, PostWei: balances.after, GasUsed: observed.gas}, nil
}

// delegatedStateDiff reads a transaction-level prestate diff from a separately
// qualified, trusted Ethereum endpoint. It does not admit transactions or
// settle orders. A caller must pass an already identified top-level direct
// transfer on the canonical scanner's finalized chain, then validate the
// recipient's exact balance delta and prestate delegation before using it.
func (c *Client) delegatedStateDiff(ctx context.Context, final ethsource.Header, ev Event) (delegatedTraceRead, error) {
	ctx, cancel := context.WithTimeout(ctx, maxDelegatedProofTime)
	defer cancel()
	tx, txOK := hash(ev.TxHash)
	bh, blockOK := hash(ev.BlockHash)
	to, toOK := ordinaryAddress(ev.To)
	from, fromOK := ordinaryAddress(ev.From)
	if !txOK || tx != ev.TxHash || !blockOK || bh != ev.BlockHash ||
		!fromOK || from != ev.From || !toOK || to != ev.To || from == to ||
		ev.Height <= 0 || ev.Height > final.Height || ev.Time <= 0 || ev.Time > final.Time || ev.TxIndex < 0 ||
		ev.Type < 0 || ev.Type > 2 || ev.GasLimit < 21000 || ev.GasLimit > maxDelegatedDirectGas {
		return delegatedTraceRead{}, ethsource.ErrInvalid
	}
	if len(ev.Raw) == 0 || len(ev.Raw) > 78 || ev.Raw[0] < '1' || ev.Raw[0] > '9' {
		return delegatedTraceRead{}, ethsource.ErrInvalid
	}
	for i := 1; i < len(ev.Raw); i++ {
		if ev.Raw[i] < '0' || ev.Raw[i] > '9' {
			return delegatedTraceRead{}, ethsource.ErrInvalid
		}
	}
	if raw, ok := new(big.Int).SetString(ev.Raw, 10); !ok || raw.BitLen() > 256 {
		return delegatedTraceRead{}, ethsource.ErrInvalid
	}

	if err := c.checkDelegatedFinality(ctx, final); err != nil {
		return delegatedTraceRead{}, err
	}
	anchor, fee, err := c.delegatedTraceAnchor(ctx, ev.Height)
	if err != nil {
		return delegatedTraceRead{}, err
	}
	if anchor.Hash != bh || anchor.Time != ev.Time ||
		(ev.Height == final.Height && anchor != final) {
		return delegatedTraceRead{}, evidence("delegated receipt anchor")
	}
	if fee == to {
		return delegatedTraceRead{}, ErrDelegatedFeeRecipient
	}
	receiptRaw, err := c.request(ctx, []call{rpc(1, "eth_getTransactionReceipt", tx)}, maxReceiptBody)
	if err != nil {
		return delegatedTraceRead{}, err
	}
	var r receipt
	if err := json.Unmarshal(receiptRaw[0], &r); err != nil || r.Logs == nil {
		return delegatedTraceRead{}, evidence("delegated receipt envelope")
	}
	height, hOK := quantity(r.BlockNumber)
	idx, idxOK := quantity(r.TransactionIndex)
	used, gasOK := quantity(r.GasUsed)
	if r.TransactionHash != tx || r.BlockHash != bh || !hOK || height != ev.Height ||
		!idxOK || idx != ev.TxIndex || r.From != from || r.To != to ||
		!gasOK || used < 21000 || used > ev.GasLimit || (ev.GasUsed != 0 && ev.GasUsed != used) {
		return delegatedTraceRead{}, evidence("delegated receipt identity or gas")
	}
	switch r.Status {
	case "0x1":
		// Only an exact successful receipt can reach prestate tracing.
	case "0x0":
		if len(r.Logs) != 0 {
			return delegatedTraceRead{}, evidence("reverted delegated receipt contains logs")
		}
		check, feeAgain, err := c.delegatedTraceAnchor(ctx, ev.Height)
		if err != nil {
			return delegatedTraceRead{}, err
		}
		if check != anchor || feeAgain != fee {
			return delegatedTraceRead{}, evidence("delegated block changed during reverted receipt")
		}
		return delegatedTraceRead{}, ErrDelegatedReceiptReverted
	default:
		return delegatedTraceRead{}, evidence("delegated receipt status")
	}

	reply, err := c.request(ctx, []call{rpc(1, "debug_traceTransaction", tx, map[string]any{
		"tracer":  "prestateTracer",
		"timeout": "5s",
		"tracerConfig": map[string]bool{
			"diffMode":       true,
			"disableStorage": true,
		},
	})}, maxDelegatedTraceBody)
	if err != nil {
		return delegatedTraceRead{}, err
	}
	check, feeAgain, err := c.delegatedTraceAnchor(ctx, ev.Height)
	if err != nil {
		return delegatedTraceRead{}, err
	}
	if check != anchor || feeAgain != fee {
		return delegatedTraceRead{}, evidence("delegated block changed during trace")
	}
	return delegatedTraceRead{raw: reply[0], gas: used}, nil
}

// Require the current trace provider to be live, but recheck rather than age
// out the durable finalized anchor. Otherwise a backlog older than thirty
// minutes could never recover even on a healthy provider.
func (c *Client) checkDelegatedFinality(ctx context.Context, observedFinal ethsource.Header) error {
	p := c.pin.Load()
	var live ethsource.Header
	if p == nil || time.Since(p.at) >= 12*time.Second {
		h, err := c.Heads(ctx)
		if err != nil {
			return err
		}
		live = h.Finalized
	} else {
		live = p.final
	}
	now := time.Now().Unix()
	if live.Time < now-1800 || live.Time > now+5 {
		return ethsource.ErrEvidence
	}
	return c.checkPin(ctx, observedFinal)
}

func (c *Client) delegatedTraceAnchor(ctx context.Context, height int64) (ethsource.Header, string, error) {
	raw, err := c.request(ctx, []call{rpc(1, "eth_getBlockByNumber", numeric(height), false)}, 768<<10)
	if err != nil {
		return ethsource.Header{}, "", err
	}
	var b struct {
		Number, Hash, Timestamp, Miner string
	}
	if json.Unmarshal(raw[0], &b) != nil {
		return ethsource.Header{}, "", evidence("delegated numbered block")
	}
	n, nOK := quantity(b.Number)
	h, hOK := hash(b.Hash)
	t, tOK := quantity(b.Timestamp)
	fee, fOK := hexFixed(b.Miner, 20)
	if !nOK || n != height || !hOK || !tOK || t <= 0 || !fOK || fee != b.Miner {
		return ethsource.Header{}, "", evidence("delegated numbered block fields")
	}
	return ethsource.Header{Height: n, Hash: h, Time: t}, fee, nil
}
