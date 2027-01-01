// Package dialog turns authenticated Telegram updates into private, read-only
// Huetix bot replies. The receiver owns transport, deduplication and delivery.
package dialog

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/telegrammanage"
)

// Directory provides the current installation's project-scoped projections.
// Projects returns only active projects with active grants for the caller.
// The receiver must keep authorization and reads inside the same transaction.
// The dialog checks the current grant before each Orders, Order or Metrics read.
type Directory interface {
	Projects(ctx context.Context, tx *sql.Tx, userID int64) ([]Project, error)
	Orders(ctx context.Context, tx *sql.Tx, projectID, search string, offset, limit int) (OrderPage, error)
	Order(ctx context.Context, tx *sql.Tx, projectID, orderID string) (Order, error)
	Metrics(ctx context.Context, tx *sql.Tx, projectID string, days int) (Metrics, error)
}

type Project struct {
	ID       string
	Name     string
	Revision int64
	Mask     telegrammanage.PermissionMask
}

type OrderPage struct {
	Orders  []Order
	HasMore bool
}

// Order.Amount is an exact display decimal string, paired with its saved asset.
// The Order method returns a zero Order or sql.ErrNoRows when the order is absent.
type Order struct {
	ID        string
	Status    string
	Amount    string
	Asset     string
	CreatedAt time.Time
}

// Metrics counts orders created in the given rolling window. Paid counts
// confirmations among those orders. Other counts derive from the current state.
type Metrics struct {
	Total   int64
	Paid    int64
	Pending int64
	Expired int64
}

type Call struct {
	Method   string
	Payload  json.RawMessage
	Fallback *Call
}

// Issuer is optional. It must recheck the live bot and grant and resolve retry
// attempts by intentID, including when the original commit result is unknown.
// amountUSD is a positive two-decimal USD string for the USDT/BSC checkout path.
type Issuer interface {
	CreateLink(ctx context.Context, userID int64, projectID string, revision int64, intentID, amountUSD string) (string, error)
}

// LinkReader optionally resolves the last successfully confirmed invoice intent
// by its exact key. It must recheck authorization and only read existing state;
// missing records return sql.ErrNoRows or ErrInvoiceUnavailable.
type LinkReader interface {
	ReadLink(ctx context.Context, userID int64, projectID string, revision int64, intentID, amountUSD string) (string, error)
}
