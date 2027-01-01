package gateway

import (
	"context"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/bnbsource"
	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
)

const bnbProbeWriteBudget = 3 * time.Second

// Close only the exact in-process probe, never a ticket discovered at startup.
func (w *BNBObservationWorker) finishNativeProbe(ctx context.Context, p bnbstore.FrontierProbe, proof *bnbsource.Boundary) error {
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), bnbProbeWriteBudget)
	defer cancel()
	return w.store.FinishFrontierProbe(write, p, proof)
}

func (w *BNBObservationWorker) finishPersistedNativeHold(ctx context.Context, snap bnbstore.Snapshot) error {
	if snap.HoldScoped {
		return nil
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), bnbProbeWriteBudget)
	defer cancel()
	return w.readiness.FinalizeFrontierHold(write, snap)
}

func (w *BNBObservationWorker) acceptNativeProbe(ctx context.Context, p bnbstore.FrontierProbe, proof bnbsource.Boundary) error {
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), bnbProbeWriteBudget)
	defer cancel()
	return w.store.AcceptFrontierProbe(write, p, proof)
}
