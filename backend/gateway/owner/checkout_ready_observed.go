package owner

import (
	"context"
	"net/http"
	"time"
)

const (
	checkoutObservedBudget    = 120 * time.Millisecond
	checkoutObservedMinBudget = 200 * time.Millisecond
)

type checkoutObservedKey struct{}
type checkoutObservedReader func(context.Context, string, time.Time, time.Time, time.Time) *int64

// WithCheckoutObserved attaches the optional scoped read capability. Only the
// trusted server composition may supply it. The reader must use its isolated
// read role, recheck current opt-ins, respect cancellation and return only a
// cutoff-bounded, positive observed count, never fabricated coverage or zero.
// It is not an authorization, browser signal, storage installer or route.
func WithCheckoutObserved(r *http.Request, read func(context.Context, string, time.Time, time.Time, time.Time) *int64) *http.Request {
	if r == nil || read == nil {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), checkoutObservedKey{}, checkoutObservedReader(read)))
}

// Omit request-scoped values from the optional analytics read, retaining
// cancellation and the bounded deadline.
type checkoutObservedScope struct{ context.Context }

func (checkoutObservedScope) Value(any) any { return nil }

// applyCheckoutObservation runs only on a completed stock financial read and
// before the normal completion owner authorization. The caller's finance facts
// already committed; optional observation never modifies them or infers served.
// No selected reader leaves the stock state unchanged. Selection alone does
// not certify opt-ins, availability or historic coverage. Without trustworthy
// positive observation the selected reader's count remains unknown and null.
func applyCheckoutObservation(ctx context.Context, data *checkoutAnalyticsData, project string, from, to time.Time) {
	if ctx == nil || ctx.Err() != nil || data == nil || data.CheckoutReady.State != "not_instrumented" ||
		data.EligibleInvoices < 0 || !to.After(from) || to.Sub(from) > 31*24*time.Hour {
		return
	}
	read, ok := ctx.Value(checkoutObservedKey{}).(checkoutObservedReader)
	if !ok || read == nil {
		return
	}
	asOf, err := time.Parse(time.RFC3339Nano, data.AsOf)
	if err != nil || asOf.IsZero() {
		return
	}
	unknown := checkoutReadyAnalytics{State: "unknown"}
	deadline, limited := ctx.Deadline()
	if data.EligibleInvoices == 0 || (limited && time.Until(deadline) < checkoutObservedMinBudget) {
		data.CheckoutReady = unknown
		return
	}
	bounded, cancel := context.WithTimeout(ctx, checkoutObservedBudget)
	defer cancel()
	value := read(checkoutObservedScope{bounded}, project, from, to, asOf.UTC())
	if ctx.Err() != nil {
		return
	}
	data.CheckoutReady = unknown
	if value == nil || bounded.Err() != nil {
		return
	}
	count := *value
	if count > 0 && count <= data.EligibleInvoices {
		data.CheckoutReady = checkoutReadyAnalytics{State: "observed_lower_bound", Count: &count}
	}
}
