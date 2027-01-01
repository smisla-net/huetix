package orderhttp

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

type invoiceDiagnosticsReader interface {
	ReadInvoiceDiagnostics(context.Context, string, string) (orderstore.InvoiceDiagnostics, error)
}

type bscInvoiceDiagnosticsReader interface {
	ReadBSCInvoiceDiagnostics(context.Context, string, string) (orderstore.InvoiceDiagnostics, error)
}

type invoiceDiagnosticsResponse struct {
	TradeID      string               `json:"trade_id"`
	Method       string               `json:"method"`
	PaymentState string               `json:"payment_state"`
	IssuedAt     time.Time            `json:"issued_at"`
	ExpiresAt    time.Time            `json:"expires_at"`
	BookingState string               `json:"booking_state"`
	Inclusion    invoiceInclusionWire `json:"inclusion"`
	Callback     *invoiceCallbackWire `json:"callback"`
}

type invoiceInclusionWire struct {
	State      string     `json:"state"`
	IncludedAt *time.Time `json:"included_at,omitempty"`
}

type invoiceCallbackWire struct {
	EventID             string     `json:"event_id,omitempty"`
	State               string     `json:"state"`
	ClaimCount          *int64     `json:"claim_count,omitempty"`
	LastRecordedFailure string     `json:"last_recorded_failure,omitempty"`
	ScheduledRetryAt    *time.Time `json:"scheduled_retry_at,omitempty"`
	AcknowledgedAt      *time.Time `json:"acknowledged_at,omitempty"`
}

// This optional owner-only surface stands apart from existing order-evidence
// and buyer/merchant read contracts. No storage driver values reach the wire.
func (h *Handler) ownerInvoiceDiagnostics() gin.HandlerFunc {
	slots := make(chan struct{}, 2)
	return func(c *gin.Context) {
		privacy(c)
		r := c.Request
		project, trade := c.Param("project_id"), c.Param("trade_id")
		if !h.admit(r, h.config.OwnerOrigin, true) || !projectPattern.MatchString(project) {
			c.Status(http.StatusNotFound)
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			ownerError(c, http.StatusBadRequest, "invalid_request")
			return
		}
		if !validTradeID(trade) {
			ownerError(c, http.StatusNotFound, "order_diagnostics_not_available")
			return
		}
		ctx, stop := context.WithTimeout(r.Context(), 1500*time.Millisecond)
		defer stop()
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			c.Header("Retry-After", "2")
			ownerError(c, http.StatusServiceUnavailable, "order_diagnostics_unavailable")
			return
		}
		if ctx.Err() != nil {
			ownerError(c, http.StatusServiceUnavailable, "order_diagnostics_unavailable")
			return
		}
		r = r.WithContext(ctx)
		if !h.authorizeOwner(c, r, project, "order_diagnostics_not_available") {
			return
		}
		var read func(context.Context, string, string) (orderstore.InvoiceDiagnostics, error)
		withUSDC := h.config.USDC != nil
		if withUSDC {
			// The standard dispatcher is present in the explicitly migrated
			// profile even with issuance disabled and no source. A malformed
			// mount must not be disguised by reading the old profile.
			if reader, ok := h.config.Store.(bscInvoiceDiagnosticsReader); ok && h.config.USDC.Reader.DB != nil {
				read = reader.ReadBSCInvoiceDiagnostics
			}
		} else if reader, ok := h.config.Store.(invoiceDiagnosticsReader); ok {
			read = reader.ReadInvoiceDiagnostics
		}
		if read == nil {
			ownerError(c, http.StatusServiceUnavailable, "order_diagnostics_unavailable")
			return
		}
		data, err := read(ctx, project, trade)
		readTON, readTRON, readEthereum, readBNB := false, false, false, false
		if errors.Is(err, orderstore.ErrMissing) {
			// Only the actual catalog-backed store knows the TON schema is
			// mounted. A BSC storage failure must never turn into a TON 404.
			if stock, ok := h.config.Store.(*orderstore.Store); ok && stock != nil && stock.TONCatalog {
				readTON = true
				data, err = stock.ReadTONInvoiceDiagnostics(ctx, project, trade)
			}
		}
		if errors.Is(err, orderstore.ErrMissing) && h.config.TRON != nil && h.config.TRON.ReadInvoiceDiagnostics != nil {
			// The stock TRON dispatcher is installed with its schema, even
			// with source and issuance off. Do not mask earlier store errors.
			readTRON = true
			data, err = h.config.TRON.ReadInvoiceDiagnostics(ctx, project, trade)
		}
		if errors.Is(err, orderstore.ErrMissing) && h.config.Ethereum != nil && h.config.Ethereum.ReadInvoiceDiagnostics != nil {
			// Ethereum's mounted catalog, not its optional source, owns saved
			// token and both native profiles. An earlier rail's error stays visible.
			readEthereum = true
			data, err = h.config.Ethereum.ReadInvoiceDiagnostics(ctx, project, trade)
		}
		if errors.Is(err, orderstore.ErrMissing) && h.config.BNB != nil {
			// The ordinary BNB catalog exists even without a configured source
			// or issuer. Never let an adapter select a different scoped DB.
			stock, ok := h.config.Store.(*orderstore.Store)
			if !ok || stock == nil || stock.DB == nil || h.config.BNB.Reader.DB != stock.DB {
				err = orderstore.ErrUnavailable
			} else {
				readBNB = true
				data, err = stock.ReadBNBInvoiceDiagnostics(ctx, project, trade)
			}
		}
		if !h.authorizeOwner(c, r, project, "order_diagnostics_not_available") {
			return
		}
		if errors.Is(err, orderstore.ErrMissing) {
			ownerError(c, http.StatusNotFound, "order_diagnostics_not_available")
			return
		}
		methodAllowed := data.Method == "usdt.bep20" || (withUSDC && data.Method == "usdc.bep20")
		if readBNB {
			methodAllowed = data.Method == "bsc.bnb"
		} else if readEthereum {
			methodAllowed = isEthereumToken(data.Method) || data.Method == "ethereum.eth"
		} else if readTRON {
			methodAllowed = isTRON(data.Method)
		} else if readTON {
			methodAllowed = data.Method == orderstore.TONNativeMethod || data.Method == orderstore.TONUSDTMethod
		}
		if err != nil || data.TradeID != trade || !methodAllowed {
			ownerError(c, http.StatusServiceUnavailable, "order_diagnostics_unavailable")
			return
		}
		c.JSON(http.StatusOK, gin.H{"code": http.StatusOK, "data": invoiceDiagnosticsWire(data)})
	}
}

func invoiceDiagnosticsWire(o orderstore.InvoiceDiagnostics) invoiceDiagnosticsResponse {
	result := invoiceDiagnosticsResponse{
		TradeID: o.TradeID, Method: o.Method, PaymentState: o.PaymentState,
		IssuedAt: o.IssuedAt, ExpiresAt: o.ExpiresAt, BookingState: "not_recorded",
		Inclusion: invoiceInclusionWire{State: "not_recorded"},
	}
	if o.NetworkConfirmed && o.Method == "ethereum.eth" && !o.BookingRecorded &&
		(o.PaymentState == "waiting" || o.PaymentState == "expired") {
		// No tx identifier or webhook before a committed payment effect.
		result.Inclusion.State = "network_confirmed"
	}
	if o.BookingRecorded {
		result.BookingState = "recorded"
		result.Inclusion.State = "unavailable"
		if o.InclusionAt != nil {
			result.Inclusion = invoiceInclusionWire{State: "recorded", IncludedAt: o.InclusionAt}
		}
	}
	if d := o.Callback; d != nil {
		result.Callback = &invoiceCallbackWire{
			EventID: d.EventID, State: d.State, ClaimCount: d.ClaimCount,
			LastRecordedFailure: d.LastRecordedFailure, ScheduledRetryAt: d.RetryDueAt,
			AcknowledgedAt: d.AcknowledgedAt,
		}
	}
	return result
}
