package owner

import (
	"bytes"
	"encoding/csv"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

const merchantReportCSVContentType = "text/csv; charset=utf-8"
const merchantReportCSVDisposition = "attachment; filename=\"huetix-project-report.csv\""

// An explicit opt-in, not general Accept negotiation. Existing clients with
// lists, weights or wildcards keep the JSON representation unchanged.
func wantsMerchantReportCSV(header http.Header) bool {
	values := header.Values("Accept")
	if len(values) != 1 {
		return false
	}
	value := strings.Trim(values[0], " \t")
	return len(value) == len("text/csv") && strings.EqualFold(value, "text/csv")
}

var merchantReportCSVFields = [...]string{
	"row_kind", "from_utc", "to_utc", "invoice_time_basis", "payment_time_basis",
	"coverage", "excludes", "delegated_ethereum_evidence", "method", "network",
	"asset", "decimals", "invoice_count", "invoiced_atomic", "invoiced_amount",
	"payment_count", "paid_atomic", "paid_amount",
}

// Scalar fields are fixed metadata/rail identifiers or exact numbers. A
// restrictive alphabet also fails closed if an unexpected field is added;
// CSV quoting alone does not stop spreadsheet formula interpretation.
var merchantReportCSVScalar = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:;-]*$`)

func encodeMerchantReportCSV(data merchantReportData) ([]byte, error) {
	var buffer bytes.Buffer
	out := csv.NewWriter(&buffer)
	out.UseCRLF = true
	if err := out.Write(merchantReportCSVFields[:]); err != nil {
		return nil, err
	}

	common := []string{"total", data.From, data.To, data.InvoiceTimeBasis, data.PaymentTimeBasis,
		data.Coverage, strings.Join(data.Excludes, ";"), strconv.FormatBool(data.DelegatedEthereumEvidence)}
	write := func(row []string) error {
		for _, value := range row {
			if value != "" && !merchantReportCSVScalar.MatchString(value) {
				return errReportEvidence
			}
		}
		return out.Write(row)
	}
	if len(data.Totals) == 0 {
		row := make([]string, len(merchantReportCSVFields))
		copy(row, common)
		row[0] = "empty"
		if err := write(row); err != nil {
			return nil, err
		}
	}
	for _, total := range data.Totals {
		rail, ok := reportRails[total.Method]
		if !ok || total.Network != rail.network || total.Asset != rail.asset || total.Decimals != rail.decimals ||
			total.InvoiceCount < 0 || total.PaymentCount < 0 {
			return nil, errReportEvidence
		}
		invoiced, invoiceOK := reportDecimal(total.InvoicedAtomic, rail.decimals)
		paid, paymentOK := reportDecimal(total.PaidAtomic, rail.decimals)
		if !invoiceOK || !paymentOK || invoiced != total.InvoicedAmount || paid != total.PaidAmount {
			return nil, errReportEvidence
		}
		row := append(common, total.Method, total.Network, total.Asset, strconv.Itoa(total.Decimals),
			strconv.FormatInt(total.InvoiceCount, 10), total.InvoicedAtomic, total.InvoicedAmount,
			strconv.FormatInt(total.PaymentCount, 10), total.PaidAtomic, total.PaidAmount)
		if err := write(row); err != nil {
			return nil, err
		}
	}

	out.Flush()
	if err := out.Error(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}
