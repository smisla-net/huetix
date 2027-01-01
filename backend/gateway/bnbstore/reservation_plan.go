package bnbstore

import "github.com/smisla-net/huetix/backend/gateway/bnbsource"

// NativeReservationKey is the amount-collision domain; a native BNB amount
// never collides with an equal raw number of BEP-20 units. There is no
// artificial contract, WBNB marker, or separate merchant-order identity here.
type NativeReservationKey struct {
	ChainID    uint64
	Method     string
	Recipient  string
	PayableWei string
}

// NativeReservationProposal is an in-memory plan only, not a reservation.
// The eventual common issuer must recheck watch/project authorization,
// callback opt-in, and occupied windows under its transaction/locks.
type NativeReservationProposal struct {
	Key    NativeReservationKey
	Watch  Watch
	Terms  NativeTerms
	Amount NativeAmount
}

// FirstAvailable selects the least candidate not in the transaction's
// supplied occupied set (which must include imported active obligations).
// This neither writes nor establishes persistent uniqueness: the common
// issuer must create the order and reserve the amount in one commit.
func (p NativeAmountPlan) FirstAvailable(watch Watch, occupied map[NativeReservationKey]struct{}) (NativeReservationProposal, error) {
	if !validProject(watch.ProjectID) || !validRecipient(watch.Recipient) ||
		!validQuantity(watch.StartHeight) || watch.StartHeight <= 1 || !validHex(watch.StartParentHash, 64) {
		return NativeReservationProposal{}, ErrInvalid
	}
	for i := int64(0); i < p.count; i++ {
		a := p.amount(i)
		key := NativeReservationKey{ChainID: bnbsource.ChainID, Method: bnbsource.Method,
			Recipient: watch.Recipient, PayableWei: a.PayableWei}
		if _, reserved := occupied[key]; !reserved {
			return NativeReservationProposal{Key: key, Watch: watch, Terms: p.terms, Amount: a}, nil
		}
	}
	return NativeReservationProposal{}, ErrNativeCapacity
}
