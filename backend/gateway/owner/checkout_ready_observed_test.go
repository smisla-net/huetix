package owner

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func TestCheckoutReadyOptionalReportBridge(t *testing.T) {
	type secretKey struct{}
	from := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	to, asOf := from.Add(24*time.Hour), from.Add(30*time.Hour)
	const project = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	initial := checkoutAnalyticsData{
		AsOf: asOf.Format(time.RFC3339Nano), EligibleInvoices: 4, BookedInvoices: 3,
		CallbackACKRecordedInvoices: 2, CallbackACKNotRecordedInvoices: 1,
		CheckoutReady: checkoutReadyAnalytics{State: "not_instrumented"},
	}
	fresh := func() *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/api/admin/projects/"+project+"/checkout-analytics", nil)
		// An untrusted header cannot attach a capability.
		req.Header.Set("X-Checkout-Observed", "count=4")
		return req.WithContext(context.WithValue(req.Context(), secretKey{}, "private-test-value"))
	}

	t.Run("unselected reader preserves not instrumented and money", func(t *testing.T) {
		data := initial
		r := fresh()
		if WithCheckoutObserved(r, nil) != r {
			t.Fatal("nil observer changed the request")
		}
		applyCheckoutObservation(r.Context(), &data, project, from, to)
		if !reflect.DeepEqual(data, initial) {
			t.Fatalf("default checkout analytics changed: %#v", data)
		}
		empty := initial
		empty.EligibleInvoices, empty.BookedInvoices = 0, 0
		empty.CallbackACKRecordedInvoices, empty.CallbackACKNotRecordedInvoices = 0, 0
		want := empty
		applyCheckoutObservation(r.Context(), &empty, project, from, to)
		if !reflect.DeepEqual(empty, want) {
			t.Fatal("an empty uninstrumented cohort must not become zero observations")
		}
	})

	t.Run("one scoped positive beyond booked remains only a lower bound", func(t *testing.T) {
		data := initial
		result := int64(4)
		calls := 0
		r := WithCheckoutObserved(fresh(), func(ctx context.Context, p string, f, end, cutoff time.Time) *int64 {
			calls++
			if p != project || !f.Equal(from) || !end.Equal(to) || !cutoff.Equal(asOf) ||
				ctx.Value(secretKey{}) != nil || ctx.Value(checkoutObservedKey{}) != nil {
				t.Fatal("optional report leaked context or changed scope/cutoff")
			}
			if d, ok := ctx.Deadline(); !ok || time.Until(d) > checkoutObservedBudget {
				t.Fatal("observation did not get a bounded context")
			}
			return &result
		})
		applyCheckoutObservation(r.Context(), &data, project, from, to)
		result = 2 // owner data must not alias a caller's value
		if calls != 1 || data.CheckoutReady.State != "observed_lower_bound" || data.CheckoutReady.Count == nil ||
			*data.CheckoutReady.Count != 4 {
			t.Fatalf("wrong lower bound: %#v (%d calls)", data.CheckoutReady, calls)
		}
		data.CheckoutReady = initial.CheckoutReady
		if !reflect.DeepEqual(data, initial) {
			t.Fatal("observation changed core financial facts")
		}
	})

	unknown := initial
	unknown.CheckoutReady = checkoutReadyAnalytics{State: "unknown"}
	t.Run("nil zero negative and out-of-cohort remain unmeasured", func(t *testing.T) {
		for _, c := range []struct{ value *int64 }{{nil}, {checkoutTestCount(0)}, {checkoutTestCount(-1)}, {checkoutTestCount(5)}} {
			data := initial
			r := WithCheckoutObserved(fresh(), func(context.Context, string, time.Time, time.Time, time.Time) *int64 { return c.value })
			applyCheckoutObservation(r.Context(), &data, project, from, to)
			if !reflect.DeepEqual(data, unknown) {
				t.Fatal("attempted observation must stay unknown with no count or effect on finance")
			}
		}
	})

	t.Run("optional timeout does not convert finance into missing data", func(t *testing.T) {
		data := initial
		r := WithCheckoutObserved(fresh(), func(ctx context.Context, _ string, _, _, _ time.Time) *int64 {
			<-ctx.Done()
			return checkoutTestCount(1)
		})
		applyCheckoutObservation(r.Context(), &data, project, from, to)
		if !reflect.DeepEqual(data, unknown) {
			t.Fatal("timed out optional observation published a count or changed finance")
		}
	})

	t.Run("selected reader reports unknown without a cohort or time budget", func(t *testing.T) {
		r := WithCheckoutObserved(fresh(), func(context.Context, string, time.Time, time.Time, time.Time) *int64 {
			t.Fatal("unqualified context consumed observer resources")
			return nil
		})
		short, stop := context.WithTimeout(r.Context(), checkoutObservedMinBudget/2)
		defer stop()
		data := initial
		applyCheckoutObservation(short, &data, project, from, to)
		if !reflect.DeepEqual(data, unknown) {
			t.Fatal("lack of budget must not be mistaken for uninstrumented or zero")
		}

		empty := initial
		empty.EligibleInvoices, empty.BookedInvoices = 0, 0
		empty.CallbackACKRecordedInvoices, empty.CallbackACKNotRecordedInvoices = 0, 0
		want := empty
		want.CheckoutReady = unknown.CheckoutReady
		applyCheckoutObservation(r.Context(), &empty, project, from, to)
		if !reflect.DeepEqual(empty, want) {
			t.Fatal("an empty selected cohort must not be mistaken for uninstrumented or zero")
		}
	})

	t.Run("invalid report inputs and cancellation never publish observations", func(t *testing.T) {
		r := WithCheckoutObserved(fresh(), func(context.Context, string, time.Time, time.Time, time.Time) *int64 {
			t.Fatal("invalid report called optional reader")
			return nil
		})
		data := initial
		badClock := initial
		badClock.AsOf = "not-a-stock-cutoff"
		applyCheckoutObservation(r.Context(), &badClock, project, from, to)
		applyCheckoutObservation(r.Context(), &data, project, to, from)
		if !reflect.DeepEqual(data, initial) || badClock.CheckoutReady != initial.CheckoutReady {
			t.Fatal("invalid report published observations")
		}

		ctx, cancel := context.WithCancel(fresh().Context())
		defer cancel()
		m := WithCheckoutObserved(fresh().WithContext(ctx), func(context.Context, string, time.Time, time.Time, time.Time) *int64 {
			cancel()
			return checkoutTestCount(1)
		})
		applyCheckoutObservation(m.Context(), &data, project, from, to)
		if !reflect.DeepEqual(data, initial) {
			t.Fatal("cancelled observation returned a count")
		}
	})
}

func checkoutTestCount(n int64) *int64 { return &n }
