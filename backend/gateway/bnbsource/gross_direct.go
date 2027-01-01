package bnbsource

import (
	"bytes"
	"context"
	"encoding/json"
	"time"
)

// GrossDirectProfile verifies gross top-level value into one configured
// recipient, not its historical code, net balance, or delegation state.
const GrossDirectProfile = "bsc-bnb-gross-direct-v1"

const grossRecipientLifetime = 20 * time.Second

// The WBNB contract is never a native gross-direct owner or sender.
const wrappedBNB = "0xbb4cdb9cbd36b01bd1cbaebf2de08d9173bc095c"

// ValidGrossRecipient rejects system and reserved addresses before a
// pending BNB registration can be saved. The live code check is separate.
func ValidGrossRecipient(addr string) bool { return grossAddress(addr) != "" }

func grossAddress(addr string) string {
	a := fixedHex(addr, 20)
	if a == "" || reservedAddress(a) || a == wrappedBNB {
		return ""
	}
	// Known high-address protocol reserves. BSC system/precompile
	// addresses in the low range are covered by reservedAddress.
	switch a {
	case "0xfffffffffffffffffffffffffffffffffffffffe", // system sender
		"0x000f3df6d732807ef1319fb7b8bb8522d0beac02", // beacon roots
		"0x0000f90827f1c53a10cb7a02335b175320002935", // history storage
		"0x00000961ef480eb55e80d19ad83579a64c007002", // withdrawal queue
		"0x0000bbddc7ce488642fb579f8b00f3a590007251": // consolidation queue
		return ""
	}
	return a
}

// NewGrossDirectVerifier binds the new profile to one already-authorized
// receiving wallet. The trusted RPC has the same contract as NewVerifier.
func NewGrossDirectVerifier(rpc RPC, recipient string) (*Client, error) {
	addr := grossAddress(recipient)
	if rpc == nil || addr == "" {
		return nil, refused("gross recipient scope")
	}
	return &Client{rpc: rpc, grossRecipient: addr}, nil
}

// NewSharedGrossDirectVerifier uses the same gross transfer profile for the
// addresses supplied by one durable watch snapshot.
func NewSharedGrossDirectVerifier(rpc RPC) *Client {
	return &Client{rpc: rpc, sharedGross: true}
}

func (c *Client) isGrossDirect() bool {
	return c.sharedGross || c.grossRecipient != ""
}

func (c *Client) supportsGrossRecipient(recipient string) bool {
	addr := grossAddress(recipient)
	return addr != "" && (c.sharedGross || addr == c.grossRecipient)
}

// RecipientEvidence is short-lived current-state compatibility evidence.
// It is opaque, tied to this client, rail and recipient, not a persisted
// permission or proof of an EOA at the later inclusion of any payment.
type RecipientEvidence struct {
	client    *Client
	recipient string
	head      Header
	checkedAt time.Time
}

func (e RecipientEvidence) Head() Header { return e.head }

// ValidFor lets the issuer recheck the lease at its own publication boundary.
// The issuer must also check its durable project/rail/recipient scope.
func (e RecipientEvidence) ValidFor(c *Client, recipient string) bool {
	return e.validAt(c, recipient, time.Now())
}

func (e RecipientEvidence) validAt(c *Client, recipient string, now time.Time) bool {
	return c != nil && e.client == c && c.supportsGrossRecipient(recipient) &&
		grossAddress(recipient) == e.recipient && !e.checkedAt.IsZero() &&
		!now.Before(e.checkedAt) && now.Sub(e.checkedAt) <= grossRecipientLifetime &&
		grossHeadFresh(e.head, now)
}

func grossHeadFresh(head Header, now time.Time) bool {
	if head.Height == 0 || head.Timestamp == 0 {
		return false
	}
	age := now.Sub(time.Unix(int64(head.Timestamp), 0))
	return age >= 0 && age <= grossRecipientLifetime
}

// CheckGrossDirectRecipient only reads code for this exact receive address at
// an already verified, still fresh finalized hash. No alternate endpoint/tag
// and no historical lookups belong to the gross payment discovery path.
func (c *Client) CheckGrossDirectRecipient(ctx context.Context, bound Boundary, recipient string) (RecipientEvidence, error) {
	if c == nil || ctx == nil || c.rpc == nil || bound.owner != c || !c.supportsGrossRecipient(recipient) {
		return RecipientEvidence{}, refused("gross recipient scope")
	}
	if !grossHeadFresh(bound.head, time.Now()) {
		return RecipientEvidence{}, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, boundBudget)
	defer cancel()
	addr := grossAddress(recipient)
	raw, err := c.call(ctx, "eth_getCode", addr, map[string]any{
		"blockHash": bound.head.Hash, "requireCanonical": true,
	})
	if err != nil {
		return RecipientEvidence{}, err
	}
	if text(raw) != "0x" {
		return RecipientEvidence{}, refused("gross current recipient code")
	}
	at := time.Now()
	if ctx.Err() != nil || !grossHeadFresh(bound.head, at) {
		return RecipientEvidence{}, ErrUnavailable
	}
	return RecipientEvidence{client: c, recipient: addr, head: bound.head, checkedAt: at}, nil
}

// grossTxKind is used only after the stock scanner has validated a plausible
// direct positive transfer's position, identities, value and empty calldata.
// Explicitly out-of-profile types/limits are not payments. Missing/malformed
// corroborating fields in a potentially supported transfer deny coverage.
func grossTxKind(raw json.RawMessage, event Event) (uint64, bool, error) {
	if grossAddress(event.Sender) == "" {
		return 0, false, nil
	}
	m, ok := object(raw)
	if !ok {
		return 0, false, refused("gross transaction object")
	}
	gas, ok := quantity64(text(m["gas"]))
	if !ok {
		return 0, false, refused("gross signed gas")
	}
	if gas != ordinaryGas {
		return 0, false, nil
	}
	kind, ok := quantity64(text(m["type"]))
	if !ok || kind > 0x7f {
		return 0, false, refused("gross transaction type")
	}
	if kind != 0 && kind != 2 {
		return 0, false, nil
	}
	empty, err := grossEmptyList(m["accessList"], kind == 2)
	if err != nil || !empty {
		return 0, false, err
	}
	empty, err = grossEmptyList(m["authorizationList"], false)
	if err != nil || !empty {
		return 0, false, err
	}
	v, ok := quantity64(text(m["v"]))
	if !ok {
		return 0, false, refused("gross signature parity")
	}
	if kind == 0 {
		if v == 27 || v == 28 {
			return 0, false, nil // unprotected legacy is not chain-bound
		}
		if v != 2*ChainID+35 && v != 2*ChainID+36 {
			return 0, false, refused("gross legacy chain")
		}
	} else {
		chain, ok := quantity64(text(m["chainId"]))
		if !ok || chain != ChainID || v > 1 {
			return 0, false, refused("gross typed chain or parity")
		}
		if yp, present := m["yParity"]; present {
			if p, ok := quantity64(text(yp)); !ok || p != v {
				return 0, false, refused("gross typed parity mismatch")
			}
		}
	}
	return kind, true, nil
}

func grossEmptyList(raw json.RawMessage, required bool) (bool, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 && !required {
		return true, nil
	}
	if len(raw) < 2 || raw[0] != '[' || raw[len(raw)-1] != ']' {
		return false, refused("gross access or authorization list")
	}
	// The enclosing object already validated JSON. A nonempty list is
	// unsupported; we do not materialize any of its items.
	return len(bytes.TrimSpace(raw[1:len(raw)-1])) == 0, nil
}
