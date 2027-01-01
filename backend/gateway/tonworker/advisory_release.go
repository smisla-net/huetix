package tonworker

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"

	"github.com/smisla-net/huetix/backend/gateway/tonsource"
)

// nativeReceiptHandoff is worker-owned, scoped to one account and one
// original stock source. It contains no advisory DB, payment or project
// authority; nobody outside the worker can close or send to its channel.
type nativeReceiptHandoff struct {
	receiver tonsource.Address
	source   *tonsource.Client
	ready    chan tonsource.NativeReceiptWitness
	offerMu  sync.Mutex
	disarmed atomic.Bool
}

// NewWithCommittedNativeReceipt is an unmounted opt-in constructor for a
// trusted caller, not enrollment or a lifecycle/lineage guard. The consumer
// must use its own context; the receive-only channel is not closed by Worker.
// Ordinary New, USDT capabilities, stock Page results and retry policy are
// unchanged. Only an eligible whole-page release opened by the same Step may queue.
func NewWithCommittedNativeReceipt(db *sql.DB, source *tonsource.Client, receiver tonsource.Address) (*Worker, <-chan tonsource.NativeReceiptWitness, error) {
	if source == nil || receiver.Raw() == "" {
		return nil, nil, tonsource.ErrConfig
	}
	w, err := New(db, source)
	if err != nil {
		return nil, nil, err
	}
	h := &nativeReceiptHandoff{receiver: receiver, source: source, ready: make(chan tonsource.NativeReceiptWitness, 1)}
	w.nativeReceipt = h
	return w, h.ready, nil
}

func (w *Worker) readReleasePage(ctx context.Context, account tonsource.Address, b tonsource.Boundary, method string, p progress, openedHere bool) (tonsource.Page, tonsource.NativeReceiptWitness, error) {
	h := w.nativeReceipt
	// Only the Step that actually opened the range still holds its full sealed
	// source pin, including root and file. The saved MC/time of a resumed range
	// cannot distinguish a different root or file. Such ranges still release
	// through stock. The helper checks a one-row Page and exact saved stop with
	// the same single Page request, never a second read.
	if h != nil && !h.disarmed.Load() && openedHere && method == nativeRail && account == h.receiver && p.next == p.head &&
		b.MCSeqno == p.pinMC && b.Time.Equal(p.pinTime) {
		return h.source.PageWithNativeReceipt(ctx, account, b, p.next, p.last)
	}
	page, err := w.source.Page(ctx, account, b, p.next, p.last)
	return page, tonsource.NativeReceiptWitness{}, err
}

func (h *nativeReceiptHandoff) offer(witness tonsource.NativeReceiptWitness) {
	if h == nil || h.disarmed.Load() || !witness.MatchesReceiver(h.receiver.Raw()) || !h.offerMu.TryLock() {
		return
	}
	defer h.offerMu.Unlock()
	if h.disarmed.Load() {
		return
	}
	select {
	case h.ready <- witness:
	default: // An absent consumer or full buffer must not delay the stock worker.
	}
}

// DisarmCommittedNativeReceipt permanently cuts off this worker's optional
// mailbox and discards its one buffered witness. It does not stop or join the
// stock worker or any consumer. Returning fences all further sends even if an
// ordinary Step already captured a witness. Only the optional enqueue uses
// this mutex, via TryLock/drop; it never waits for disarm.
func (w *Worker) DisarmCommittedNativeReceipt() {
	if w == nil || w.nativeReceipt == nil {
		return
	}
	h := w.nativeReceipt
	h.disarmed.Store(true)
	h.offerMu.Lock()
	defer h.offerMu.Unlock()
	select {
	case <-h.ready:
	default:
	}
}
