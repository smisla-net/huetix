package owner

import (
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/smisla-net/huetix/backend/gateway/utxo"
)

const utxoReportMaxInvoices = 50_000

// The period is the invoice creation cohort. Payment and delivery facts are
// read together in the same snapshot, including effects recorded after to.
const utxoReportQuery = `
WITH cohort AS (
 SELECT trade_id, project_id, network, atoms
 FROM huetix_utxo.invoices
 WHERE project_id=$1 AND network=$2 AND method=$6
   AND created_at >= $3 AND created_at < $4
 ORDER BY created_at DESC, trade_id DESC
 LIMIT $5
)
SELECT statement_timestamp(), count(*), coalesce(sum(i.atoms),0)::text,
 count(o.event_id), coalesce(sum(i.atoms) FILTER (WHERE o.event_id IS NOT NULL),0)::text,
 count(*) FILTER (WHERE d.state='delivered'),
 coalesce((SELECT incident FROM huetix_utxo.cursor WHERE network=$2),false)
FROM cohort i
LEFT JOIN huetix_utxo.callback_outbox o USING (trade_id,project_id,network)
LEFT JOIN huetix_utxo.callback_delivery d ON d.event_id=o.event_id
`

type utxoReportData struct {
	ProjectID      string `json:"project_id"`
	Network        string `json:"network"`
	Asset          string `json:"asset"`
	From           string `json:"from"`
	To             string `json:"to"`
	AsOf           string `json:"as_of"`
	Basis          string `json:"basis"`
	Issued         int64  `json:"issued"`
	IssuedSatoshis string `json:"issued_satoshis,omitempty"`
	IssuedLitoshis string `json:"issued_litoshis,omitempty"`
	Paid           int64  `json:"paid"`
	PaidSatoshis   string `json:"paid_satoshis,omitempty"`
	PaidLitoshis   string `json:"paid_litoshis,omitempty"`
	Acknowledged   int64  `json:"acknowledged"`
	ReviewRequired bool   `json:"review_required"`
}

func (s *Service) mountUTXOReport(g *gin.RouterGroup, r *utxo.Rail) {
	var name, asset string
	switch r.Method() {
	case utxo.Bitcoin:
		name, asset = "bitcoin", "BTC"
	case utxo.Litecoin:
		name, asset = "litecoin", "LTC"
	default:
		return
	}
	g.GET("/:project_id/"+name+"-report", func(c *gin.Context) {
		merchantReportAdmission(c, func(c *gin.Context) { s.utxoReport(c, r, name, asset) })
	})
}

func bitcoinReportRange(raw string) (time.Time, time.Time, bool) {
	from, to, ok := reportRange(raw)
	return from, to, ok && from.Year() >= 1 && to.Year() <= 9999 &&
		from.Equal(from.Truncate(24*time.Hour)) && to.Equal(to.Truncate(24*time.Hour))
}

func (s *Service) utxoReport(c *gin.Context, rail *utxo.Rail, name, asset string) {
	network := rail.Network()
	from, to, ok := bitcoinReportRange(c.Request.URL.RawQuery)
	if !ok || c.Request.ContentLength != 0 || len(c.Request.TransferEncoding) != 0 {
		invalid(c)
		return
	}
	ctx, project := c.Request.Context(), c.Param("project_id")
	checkAccess := func(err error) bool {
		switch {
		case errors.Is(err, ErrUnauthorized):
			failure(c, http.StatusForbidden, "auth.session_expired")
		case errors.Is(err, ErrNotFound):
			missing(c)
		case err != nil:
			unavailable(c)
		default:
			return true
		}
		return false
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		unavailable(c)
		return
	}
	defer tx.Rollback()
	if !checkAccess(s.authorizeProject(ctx, tx, c.Request, project)) {
		return
	}
	data := utxoReportData{
		ProjectID: project, Network: network, Asset: asset, Basis: "invoice_created_at_utc",
		From: from.Format(time.RFC3339Nano), To: to.Format(time.RFC3339Nano),
	}
	var asOf time.Time
	var issued, paid string
	err = tx.QueryRowContext(ctx, utxoReportQuery, project, network, from, to, utxoReportMaxInvoices+1, rail.Method()).Scan(
		&asOf, &data.Issued, &issued, &data.Paid, &paid, &data.Acknowledged, &data.ReviewRequired,
	)
	if err != nil || tx.Rollback() != nil {
		unavailable(c)
		return
	}
	if !checkAccess(s.AuthorizeOwner(c.Request, project)) {
		return
	}
	if data.Issued > utxoReportMaxInvoices {
		failure(c, http.StatusUnprocessableEntity, name+"_report_window_too_large")
		return
	}
	if rail.Method() == utxo.Litecoin {
		data.IssuedLitoshis, data.PaidLitoshis = issued, paid
	} else {
		data.IssuedSatoshis, data.PaidSatoshis = issued, paid
	}
	data.AsOf = asOf.UTC().Format(time.RFC3339Nano)
	success(c, http.StatusOK, data)
}
