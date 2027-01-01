package dialog

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"html"
	"net/url"
	"regexp"
	"strings"
)

var (
	ErrInvoiceDenied      = errors.New("telegram_dialog_invoice_denied")
	ErrInvoiceUnavailable = errors.New("telegram_dialog_invoice_unavailable")

	invoiceIntentID = regexp.MustCompile(`^[a-f0-9]{32}$`)
	usdInput        = regexp.MustCompile(`^(0|[1-9][0-9]{0,15})(\.[0-9]{1,2})?$`)
	displayAmount   = regexp.MustCompile(`^[0-9]{1,30}(\.[0-9]{1,18})?$`)
)

func (d dialog) invoiceScreen(ctx context.Context, s *session, p Project, i intent, issuer Issuer) (screen, error) {
	project := html.EscapeString(d.locale.projectName(p))
	back := button{d.locale.text("backProject"), projectIntent(p, "project")}
	cancel := button{d.locale.text("cancel"), projectIntent(p, "project")}

	switch i.View {
	case invoiceAmount:
		s.prompt = invoiceAmount
		return screen{text: d.locale.text("invoiceTitle") + project +
			d.locale.text("invoicePrompt"),
			rows: [][]button{{cancel}}}, nil
	case "invoice_review":
		amount, ok := normalizeUSD(i.Amount)
		if !ok {
			s.prompt = invoiceAmount
			return screen{text: d.locale.text("invoiceInvalid"),
				rows: [][]button{{cancel}}}, nil
		}
		var random [16]byte
		rand.Read(random[:])
		confirm := projectIntent(p, "invoice_confirm")
		confirm.Amount, confirm.IssueID = amount, hex.EncodeToString(random[:])
		return screen{text: d.locale.text("invoiceReview") + project +
			"\n\n<b>" + amount + d.locale.text("invoiceReviewHint"),
			rows: [][]button{{{d.locale.text("invoiceConfirm"), confirm}}, {{d.locale.text("invoiceChange"), projectIntent(p, invoiceAmount)}, cancel}}}, nil
	case "invoice_confirm":
		amount, validAmount := normalizeUSD(i.Amount)
		if !validAmount || amount != i.Amount || !invoiceIntentID.MatchString(i.IssueID) {
			return screen{}, errors.New("telegram_dialog_invalid_invoice_intent")
		}
		link, err := issuer.CreateLink(ctx, int64(d.update.User), p.ID, p.Revision, i.IssueID, i.Amount)
		switch {
		case errors.Is(err, ErrInvoiceDenied):
			*s = session{}
			return d.locale.unavailableScreen(d.locale.text("invoiceDenied")), nil
		case errors.Is(err, ErrInvoiceUnavailable):
			return screen{text: d.locale.text("invoiceUnavailable"),
				rows: [][]button{{back, d.locale.homeButton()}}}, nil
		case err != nil:
			// Leave the confirm button intact on rollback. The inbox retries
			// with the same intent identity whether the payment write committed or not.
			return screen{}, err
		}
		view, err := d.paymentLinkScreen(p, i.Amount, link, d.locale.text("invoiceReady"))
		if err == nil {
			view.confirmedInvoice = invoiceRecord{id: i.IssueID, amount: i.Amount}
		}
		return view, err
	}
	return screen{}, errors.New("telegram_dialog_invalid_invoice_intent")
}

func (d dialog) recoverLink(ctx context.Context, p Project, i invoiceRecord, reader LinkReader) (screen, error) {
	back := button{d.locale.text("backProject"), projectIntent(p, "project")}
	noLink := screen{
		text: d.locale.text("invoiceNone"),
		rows: [][]button{{back, d.locale.homeButton()}},
	}
	if i.id == "" {
		return noLink, nil
	}
	amount, ok := normalizeUSD(i.amount)
	if !ok || amount != i.amount || !invoiceIntentID.MatchString(i.id) {
		return screen{}, errors.New("telegram_dialog_invalid_invoice_record")
	}
	link, err := reader.ReadLink(ctx, int64(d.update.User), p.ID, p.Revision, i.id, i.amount)
	switch {
	case errors.Is(err, ErrInvoiceDenied):
		return d.locale.unavailableScreen(d.locale.text("invoiceReadDenied")), nil
	case errors.Is(err, sql.ErrNoRows) || errors.Is(err, ErrInvoiceUnavailable):
		return noLink, nil
	case err != nil:
		return screen{}, err
	default:
		return d.paymentLinkScreen(p, i.amount, link, d.locale.text("invoiceRecovered"))
	}
}

func (d dialog) paymentLinkScreen(p Project, amount, link, title string) (screen, error) {
	if !validPaymentLink(link) {
		return screen{}, errors.New("telegram_dialog_invalid_payment_link")
	}
	action := []button{{d.locale.text("backProject"), projectIntent(p, "project")}}
	if _, ok := d.directory.(Issuer); ok {
		action = append([]button{{d.locale.text("invoiceNew"), projectIntent(p, invoiceAmount)}}, action...)
	}
	return screen{text: title + "\n" + html.EscapeString(d.locale.projectName(p)) +
		" · " + amount + " USD\nUSDT · BSC\n\n" + html.EscapeString(link),
		rows: [][]button{action, {d.locale.homeButton()}}, paymentURL: link, locale: d.locale, copyLabel: d.locale.text("copy"), copyValue: link}, nil
}

func normalizeUSD(input string) (string, bool) {
	if !usdInput.MatchString(input) {
		return "", false
	}
	whole, fractional, _ := strings.Cut(input, ".")
	fractional += strings.Repeat("0", 2-len(fractional))
	if whole == "0" && fractional == "00" {
		return "", false
	}
	return whole + "." + fractional, true
}

func validPaymentLink(link string) bool {
	if len(link) == 0 || len(link) > 2048 || strings.ContainsAny(link, " \r\n\t") {
		return false
	}
	u, err := url.Parse(link)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Opaque == ""
}
