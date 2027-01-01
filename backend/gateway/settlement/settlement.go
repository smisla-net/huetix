// Package settlement consumes finalized transfers already durably ingested by the
// simple M0 scanner. It does not call an RPC or deliver callbacks.
package settlement

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math"
	"math/big"
	"strings"
	"time"
)

const (
	ChainID    = 56
	USDT       = "0x55d398326f99059ff775485246999027b3197955"
	CentPolicy = "m0-usdt-cent-allocation-v1"
)

var (
	ErrInvalid = errors.New("invalid settlement facts")
	// Only a possibly committed transaction returns ErrUnknownCommit. Never
	// translate it into a rollback, fresh invoice, or released reservation.
	ErrUnknownCommit = errors.New("settlement commit outcome unknown")
)

type Key struct {
	ChainID uint64
	TxHash  string
	Ordinal uint64
}

func canonicalHex(s string, width int) bool {
	if len(s) != width*2+2 || !strings.HasPrefix(s, "0x") {
		return false
	}
	for _, c := range s[2:] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// ID is the stable P06 event ID; a global log index, inclusion or project is
// intentionally not part of its preimage. See projectP06FixedEffectEventKeyV1.
func (k Key) ID() (string, error) {
	if k.ChainID != ChainID || !canonicalHex(k.TxHash, 32) || strings.Trim(k.TxHash[2:], "0") == "" || k.Ordinal > math.MaxUint32 {
		return "", ErrInvalid
	}
	hash, _ := hex.DecodeString(k.TxHash[2:])
	wire := binary.BigEndian.AppendUint64([]byte("huetix.project-paid.bsc.v1\x00"), k.ChainID)
	wire = append(wire, hash...)
	wire = binary.BigEndian.AppendUint32(wire, uint32(k.Ordinal))
	sum := sha256.Sum256(wire)
	return hex.EncodeToString(sum[:]), nil
}

// Event is the matching projection of the complete immutable inbox record.
// Scanner owns exact full-receipt/log validation and conflicting-inclusion detection.
type Event struct {
	Key                            Key
	Contract, Recipient, RawAmount string
	BlockHeight, BlockTime         uint64
}
type OrderState string

const (
	Waiting   OrderState = "Waiting"
	Expired   OrderState = "Expired"
	Cancelled OrderState = "Cancelled"
	Paid      OrderState = "Paid"
)

type Policy uint8

const (
	Cent              Policy = iota + 1
	LegacyWholeSecond Policy = 2
)

type Snapshot struct{ Destination, KeyRef, KeyVersion string }
type Order struct {
	ProjectID, TradeID, ExternalID string
	ChainID                        uint64
	Contract, Recipient, RawAmount string
	PriceUSD, FinalUSDT            string
	Policy                         Policy
	// FirstHeight is inclusive. For a previously saved "observed through H"
	// watermark the PG adapter supplies H+1; never infer this from the current tip.
	FirstHeight          uint64
	CreatedAt, ExpiresAt time.Time
	State                OrderState
	Callback             Snapshot
	booking              *sealedBSCBooking
}

// Only an explicitly qualified internal projection may attach non-USD
// booking. The stock projection cannot create one and never reads fiat columns.
type sealedBSCBooking struct{ materialize Materialize }

type Disposition string

const (
	Booked            Disposition = "booked"
	Unmatched         Disposition = "unmatched"
	Ambiguous         Disposition = "ambiguous"
	CancelledOrder    Disposition = "cancelled_order"
	AlreadyPaid       Disposition = "already_paid"
	InconsistentQuote Disposition = "inconsistent_quote"
	LegacyBoundary    Disposition = "legacy_boundary"
	Incident          Disposition = "incident"
)

type Result struct {
	Key                Key
	Disposition        Disposition
	ProjectID, TradeID string
}

func uint256(s string, allowZero bool) bool {
	if len(s) == 0 || len(s) > 78 || (len(s) > 1 && s[0] == '0') {
		return false
	}
	for i := range s {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	n, ok := new(big.Int).SetString(s, 10)
	return ok && n.BitLen() <= 256 && (allowZero || n.Sign() > 0)
}

func validEvent(e Event) bool {
	_, err := e.Key.ID()
	return err == nil && e.Contract == USDT && canonicalHex(e.Recipient, 20) && uint256(e.RawAmount, true) &&
		e.BlockHeight > 0 && e.BlockHeight <= math.MaxInt64 && e.BlockTime > 0 && e.BlockTime < 253402300799
}

// sameSavedUnits compares decimal text to its uint256 integer representation,
// without floats, rounding or mutation. Legacy final amounts may use all
// eighteen places. Zero padding is exact, never an inferred new quote.
func sameSavedUnits(decimal, raw string) bool {
	if len(decimal) == 0 || len(decimal) > 80 || !uint256(raw, false) {
		return false
	}
	whole, frac, point := strings.Cut(decimal, ".")
	if len(whole) == 0 || (len(whole) > 1 && whole[0] == '0') || (point && len(frac) == 0) || len(frac) > 18 {
		return false
	}
	for _, part := range []string{whole, frac} {
		for i := range part {
			if part[i] < '0' || part[i] > '9' {
				return false
			}
		}
	}
	exact := strings.TrimLeft(whole+frac+strings.Repeat("0", 18-len(frac)), "0")
	return exact == raw
}

// Match applies saved policy, never live FX or clock time. The adapter must
// return all candidates (including Paid/Cancelled and expired history) for
// the immutable address owner and exact raw units, not just active reserves.
// owner=="" and no candidates means an unassigned receipt, not an order.
func Match(e Event, owner string, orders []Order) (Result, Order, error) {
	none := Order{}
	r := Result{Key: e.Key}
	if !validEvent(e) {
		return r, none, ErrInvalid
	}
	sec := time.Unix(int64(e.BlockTime), 0).UTC()
	var match Order
	var count int
	var uncertain bool
	seen := map[string]bool{}
	for _, o := range orders {
		if owner == "" || o.ProjectID != owner || o.TradeID == "" || seen[o.TradeID] || o.ChainID != ChainID ||
			o.Contract != e.Contract || o.Recipient != e.Recipient || o.RawAmount != e.RawAmount ||
			!uint256(o.RawAmount, false) || o.FirstHeight == 0 || o.FirstHeight > math.MaxInt64 ||
			o.CreatedAt.IsZero() || !o.CreatedAt.Before(o.ExpiresAt) {
			return r, none, ErrInvalid
		}
		seen[o.TradeID] = true
		switch o.State {
		case Waiting, Expired, Cancelled, Paid:
		default:
			return r, none, ErrInvalid
		}
		switch o.Policy {
		case Cent:
			if o.CreatedAt.Nanosecond() != 0 || o.ExpiresAt.Nanosecond() != 0 || o.ExpiresAt.Sub(o.CreatedAt) != 1200*time.Second {
				return r, none, ErrInvalid
			}
		case LegacyWholeSecond:
			// Historical half-up18 uses the whole inclusion second and its original
			// microsecond-precise window. Never round it into the new cent policy.
		default:
			return r, none, ErrInvalid
		}
		if e.BlockHeight < o.FirstHeight || !sec.Before(o.ExpiresAt) {
			continue
		}
		if o.Policy == Cent {
			if sec.Before(o.CreatedAt) {
				continue
			}
		} else {
			end := sec.Add(time.Second)
			if !end.After(o.CreatedAt) {
				continue
			}
			if sec.Before(o.CreatedAt) || end.After(o.ExpiresAt) {
				uncertain = true
				continue
			}
		}
		match = o
		count++
	}
	switch {
	case count > 1 || (count > 0 && uncertain):
		r.Disposition = Ambiguous
	case uncertain:
		r.Disposition = LegacyBoundary
	case count == 0:
		r.Disposition = Unmatched
	default:
		r.ProjectID, r.TradeID = owner, match.TradeID
		switch match.State {
		case Waiting, Expired:
			if !sameSavedUnits(match.FinalUSDT, match.RawAmount) {
				r.Disposition = InconsistentQuote
				return r, none, nil
			}
			r.Disposition = Booked
			return r, match, nil
		case Cancelled:
			r.Disposition = CancelledOrder
		case Paid:
			r.Disposition = AlreadyPaid
		}
	}
	return r, none, nil
}

type Outbox struct {
	EventID, ProjectID, TradeID string
	Snapshot                    Snapshot
	SignedBody                  []byte
}

// Tx is one database transaction. LockInbox must lock the original finalized
// row; finalized conflicts are terminal Incident, never a replacement event.
// LockOrders must acquire the same address-owner lock as issuance and lock
// the matching orders before observing their current state.
type Tx interface {
	LockInbox(context.Context, Key) (Event, *Result, error)
	LockOrders(context.Context, Event) (owner string, orders []Order, err error)
	// StagePaid conditionally updates the locked order, inserts unique effects
	// on BOTH event and order, and stages exact outbox bytes. CAS/unique errors
	// must abort the transaction, not be treated as successful bookings.
	StagePaid(context.Context, Event, Order, Outbox) error
	FrozenKey(context.Context, Order) ([]byte, error)
	CompleteInbox(context.Context, Result) error
}

type Store interface {
	// Roll back on every callback error; return ErrUnknownCommit only for
	// possible commit/ack loss, not a known SQL constraint failure.
	InTx(context.Context, func(Tx) error) error
	// FreshOutcome reads a fully committed result using a new connection, with
	// effect/outbox consistency for Booked. Missing is not proof of rollback.
	FreshOutcome(context.Context, Key) (Result, bool, error)
}

// Materialize signs the frozen order values with its immutable callback-key
// version. No HTTP, external effect, or secret may escape this step.
type Materialize func(context.Context, Event, Order, []byte) ([]byte, error)

func validResult(r Result, k Key) bool {
	if r.Key != k {
		return false
	}
	switch r.Disposition {
	case Booked, AlreadyPaid, CancelledOrder, InconsistentQuote:
		return r.ProjectID != "" && r.TradeID != ""
	case Ambiguous, Unmatched, LegacyBoundary:
		return r.ProjectID == "" && r.TradeID == ""
	case Incident:
		return true
	}
	return false
}

func Settle(ctx context.Context, db Store, k Key, sign Materialize) (Result, error) {
	var out Result
	if _, e := k.ID(); e != nil || ctx == nil || db == nil || sign == nil {
		return out, ErrInvalid
	}
	err := db.InTx(ctx, func(tx Tx) error {
		e, prior, err := tx.LockInbox(ctx, k)
		if err != nil {
			return err
		}
		if e.Key != k || !validEvent(e) {
			return ErrInvalid
		}
		if prior != nil {
			if !validResult(*prior, k) {
				return ErrInvalid
			}
			out = *prior
			return nil
		}
		owner, orders, err := tx.LockOrders(ctx, e)
		if err != nil {
			return err
		}
		res, o, err := Match(e, owner, orders)
		if err != nil {
			return err
		}
		if res.Disposition == Booked {
			if o.Callback.Destination == "" || o.Callback.KeyRef == "" || o.Callback.KeyVersion == "" || o.FinalUSDT == "" || o.ExternalID == "" {
				return ErrInvalid
			}
			freeze := sign
			if o.booking != nil {
				if o.PriceUSD != "" || o.booking.materialize == nil {
					return ErrInvalid
				}
				freeze = o.booking.materialize
			} else if o.PriceUSD == "" {
				return ErrInvalid
			}
			secret, err := tx.FrozenKey(ctx, o)
			if err != nil {
				return err
			}
			defer clear(secret)
			body, err := freeze(ctx, e, o, secret)
			if err != nil {
				return err
			}
			if len(body) == 0 || len(body) > 4096 {
				return ErrInvalid
			}
			eventID, _ := k.ID()
			ob := Outbox{eventID, o.ProjectID, o.TradeID, o.Callback, append([]byte(nil), body...)}
			if err = tx.StagePaid(ctx, e, o, ob); err != nil {
				return err
			}
		}
		if err = tx.CompleteInbox(ctx, res); err != nil {
			return err
		}
		out = res
		return nil
	})
	if err == nil {
		return out, nil
	}
	if errors.Is(err, ErrUnknownCommit) && ctx.Err() == nil {
		got, ok, re := db.FreshOutcome(ctx, k)
		if re == nil && ok && validResult(got, k) {
			return got, nil
		}
	}
	return Result{}, err
}
