package gateway

import (
	"context"
	"database/sql"
	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/delivery"
	"time"
)

func (w *Workers) ConfigureBNBForTest(p bnbstore.GrossPilot, src *bnbsource.Client,
	issue bool, quote func(context.Context) (bnbstore.NativeQuote, error)) error {
	return w.configureBNBSource(p, src, issue, quote)
}

func (w *Workers) SetBNBDeliverySenderForTest(sender delivery.Sender) {
	w.delivery.Sender = sender
}

// BNBCommitFixtureForTest keeps the real mounted router and production
// issuer/consumer, substituting only the fixture's commit-ack connector.
func (w *Workers) BNBCommitFixtureForTest(db *sql.DB) (PaymentServices, *BNBObservationWorker) {
	payments := w.Payments()
	runtime := *w.bnb
	runtime.db = db
	payments.bnb = &runtime
	return payments, runtime.observer
}

type testBNBPreviewFunc func(context.Context, map[string]bool) (bnbsource.PreviewHit, error)

func (f testBNBPreviewFunc) Preview(c context.Context, a map[string]bool) (bnbsource.PreviewHit, error) {
	return f(c, a)
}
func (w *Workers) BNBPreviewFixtureForTest(f func(context.Context, map[string]bool) (bnbsource.PreviewHit, error)) (PaymentServices, func(context.Context)) {
	r := *w.bnb
	r.preview = &bnbBuyerPreview{source: testBNBPreviewFunc(f)}
	p := w.Payments()
	p.bnb = &r
	var budget bnbPreviewBudget
	return p, func(ctx context.Context) { r.previewPass(ctx, &budget) }
}

func (w *Workers) SetBNBReserveForTest(src *bnbsource.Client) {
	w.bnb.observer.cfg.Reserve = src
}

func (w *Workers) SetBNBParallelCatchupForTest() {
	w.bnb.observer.cfg.ParallelCatchup = true
}

var NewWorkspaceBNBObserverForTest = newWorkspaceBNBObserver

func (w *BNBObservationWorker) StepAndPauseForTest(ctx context.Context) (uint64, time.Duration, error) {
	started := time.Now()
	var report bnbObservationReport
	n, err := w.step(ctx, &report)
	return n, w.observationPause(report, n, err, time.Since(started)), err
}
