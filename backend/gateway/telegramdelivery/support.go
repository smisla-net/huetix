package telegramdelivery

import (
	"context"
	"regexp"
	"time"
)

var supportReference = regexp.MustCompile("^[A-F0-9]{5}-[A-F0-9]{5}$")
var supportDestination = regexp.MustCompile("^[a-z][a-z0-9_-]{0,47}$")

// Support accepts only a display reference and time, never the transcript,
// a private link, or a guest key. editID comes from the exact send receipt.
func (t *Transport) Support(ctx context.Context, r Route, token Token, reference string, at time.Time, editID int64) Outcome {
	if r.Kind != "support.message" || !validRoute(r) || !supportDestination.MatchString(r.DestinationID) ||
		!supportReference.MatchString(reference) || at.IsZero() || editID < 0 {
		return Outcome{State: Failed, Code: "binding_invalid"}
	}
	label, status := "Support request", "🟠 Needs a reply in Huetix"
	if editID > 0 {
		status = "✅ Replied in Huetix"
	}
	switch r.Locale {
	case "ru":
		label, status = "Обращение", "🟠 Нужен ответ в Huetix"
		if editID > 0 {
			status = "✅ Ответили в Huetix"
		}
	case "zh-CN":
		label, status = "客服工单", "🟠 请在 Huetix 中回复"
		if editID > 0 {
			status = "✅ 已在 Huetix 中回复"
		}
	}
	text := "💬 " + label + " #" + reference + "\n" + status + "\n\n" + r.DestinationID + " · " + at.UTC().Format("2006-01-02 15:04 UTC")
	wire, admit, observeFinal, cancel := deliveryWireContext(ctx)
	defer cancel()
	return t.postAdmitted(wire, r, token, text, editID, admit, observeFinal)
}
