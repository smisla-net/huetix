package dialog

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/telegrammanage"
)

const inlinePageSize = 50

// Only a direct chat with this bot may offer a personal result. Elsewhere
// answer with the existing private deep link, without even loading grants.
type inlineDirectory interface {
	InlineEnabled() bool
	InlineOrders(ctx context.Context, tx *sql.Tx, id, term, status, after string, limit int) (OrderPage, error)
}

func inlineEnabled(dir Directory) bool {
	provider, ok := dir.(inlineDirectory)
	return ok && provider.InlineEnabled()
}

var (
	selectionCommand = regexp.MustCompile(`^/(project|order)_[a-z2-7]{23}$`)
	searchCursor     = regexp.MustCompile(`^page_[a-z2-7]{23}$`)
)

type inlineSearch struct {
	raw, term, status, offset string
	orders                    bool
}

func parseSearch(in map[string]json.RawMessage) *inlineSearch {
	var q inlineSearch
	if string(in["chat_type"]) != `"sender"` || in["location"] != nil ||
		string(in["query"]) == "null" || json.Unmarshal(in["query"], &q.raw) != nil ||
		string(in["offset"]) == "null" || json.Unmarshal(in["offset"], &q.offset) != nil ||
		q.offset != "" && !searchCursor.MatchString(q.offset) || utf8.RuneCountInString(q.raw) > 256 {
		return nil
	}
	for _, r := range q.raw {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return nil
		}
	}
	raw := strings.TrimSpace(q.raw)
	switch {
	case raw == "", raw == "projects":
	case strings.HasPrefix(raw, "projects?search="):
		q.term = strings.TrimSpace(strings.TrimPrefix(raw, "projects?search="))
	case raw == "orders":
		q.orders = true
	case strings.HasPrefix(raw, "orders?search="):
		q.orders = true
		q.term = strings.TrimSpace(strings.TrimPrefix(raw, "orders?search="))
	case strings.HasPrefix(raw, "orders?status="):
		status, term, ok := strings.Cut(strings.TrimPrefix(raw, "orders?status="), "&search=")
		if !ok || (status != "paid" && status != "waiting" && status != "expired") {
			return nil
		}
		q.orders, q.status, q.term = true, status, strings.TrimSpace(term)
	default:
		if strings.ContainsAny(raw, "?=") {
			return nil
		}
		q.term = raw
	}
	if utf8.RuneCountInString(q.term) > 128 {
		return nil
	}
	return &q
}

func switchQuery(i intent) string {
	switch i.View {
	case projectSearch:
		return "projects?search="
	case orderSearch:
		return "orders?search="
	}
	return ""
}

func (q inlineSearch) digest() string {
	h := sha256.Sum256([]byte(q.raw))
	return hex.EncodeToString(h[:])
}

// Neither the posted command nor the continuation contains an object ID.
// Reuse the existing private, short-lived button store with disjoint namespaces.
func opaque(prefix string) string {
	var b [14]byte
	rand.Read(b[:])
	return prefix + "_" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:]))
}

func (d dialog) lookup(ctx context.Context, handle string) (intent, error) {
	d.update.CallbackHandle = handle
	return d.loadButton(ctx)
}

func (d dialog) selected(ctx context.Context, s session) (intent, error) {
	handle := d.update.selection
	i, err := d.lookup(ctx, handle)
	if err != nil {
		return intent{}, err
	}
	kind, _, _ := strings.Cut(handle, "_")
	if kind != i.View || (kind != "project" && kind != "order") || !projectID.MatchString(i.ProjectID) || i.Revision <= 0 ||
		kind == "order" && (i.ProjectID != s.projectID || i.Revision != s.revision || i.OrderID == "") {
		return intent{}, sql.ErrNoRows
	}
	// navigate rechecks the current grant. render then invalidates all handles
	// for this actor atomically, even when the grant was revoked in between.
	return i, nil
}

type article struct {
	title, desc string
	selection   intent
}

func (d dialog) search(ctx context.Context) ([]Call, error) {
	q, u := d.update.query, d.update
	fallback := []Call{inlineReply(u.locale, u.inlineID)}
	s, err := d.loadSession(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return fallback, nil
	}
	if err != nil {
		return nil, err
	}
	d.locale = preferredLanguage(s.preference, u.locale)
	fallback = []Call{inlineReply(d.locale, u.inlineID)}
	if q == nil || !inlineEnabled(d.directory) {
		return fallback, nil
	}
	var after intent
	if q.offset != "" {
		after, err = d.lookup(ctx, q.offset)
		if errors.Is(err, sql.ErrNoRows) {
			return fallback, nil
		}
		if err != nil {
			return nil, err
		}
		if after.View != "page" || after.Search != q.digest() {
			return fallback, nil
		}
	}
	projects, err := d.projects(ctx)
	if err != nil {
		return nil, err
	}
	var items []article
	var more bool
	if q.orders {
		p, ok := currentProject(projects, s.view("orders"))
		if !ok || p.Mask&telegrammanage.PermitOrdersRead == 0 ||
			q.offset != "" && (p.ID != after.ProjectID || p.Revision != after.Revision) {
			return fallback, nil
		}
		page, err := d.directory.(inlineDirectory).InlineOrders(ctx, d.tx, p.ID, q.term, q.status, after.OrderID, inlinePageSize)
		if err != nil {
			return nil, err
		}
		if len(page.Orders) > inlinePageSize || page.HasMore && len(page.Orders) != inlinePageSize {
			return nil, errors.New("telegram_inline_order_page")
		}
		for _, o := range page.Orders {
			if o.ID == "" || len(o.ID) > 256 {
				return nil, errors.New("telegram_inline_order_id")
			}
			i := projectIntent(p, "order")
			i.OrderID = o.ID
			title := d.locale.orderStatus(o.Status).caption()
			if a := orderAmount(o); a != "" {
				st := d.locale.orderStatus(o.Status)
				title = st.icon + " " + a + "  ·  " + st.label
			}
			desc := d.locale.projectName(p) + "  ·  " + d.locale.dateInUTC(o.CreatedAt) + "\n" + label(o.ID, 64)
			items = append(items, article{title, desc, i})
		}
		more = page.HasMore
	} else {
		names := d.locale.projectLabels(projects)
		started := q.offset == ""
		term := strings.ToLower(q.term)
		for _, p := range projects {
			if !started {
				if p.ID == after.ProjectID && p.Revision == after.Revision {
					started = true
				}
				continue
			}
			if !strings.Contains(strings.ToLower(p.Name), term) && !strings.Contains(p.ID, term) {
				continue
			}
			if len(items) == inlinePageSize {
				more = true
				break
			}
			var rights []string
			if p.Mask&telegrammanage.PermitOrdersRead != 0 {
				rights = append(rights, d.locale.text("rightOrders"))
			}
			if p.Mask&telegrammanage.PermitMetricsRead != 0 {
				rights = append(rights, d.locale.text("rightMetrics"))
			}
			if p.Mask&telegrammanage.PermitInvoiceCreate != 0 {
				rights = append(rights, d.locale.text("rightLinks"))
			}
			items = append(items, article{"📁 " + names[p.ID], strings.Join(rights, " · "), projectIntent(p, "project")})
		}
	}
	results := make([]map[string]any, 0, len(items))
	handles := make(map[string]intent, len(items)+1)
	for _, item := range items {
		h := opaque(item.selection.View)
		handles[h] = item.selection
		results = append(results, map[string]any{"type": "article", "id": h, "title": item.title, "description": item.desc,
			"input_message_content": map[string]string{"message_text": "/" + h}})
	}
	next := ""
	if more {
		last := items[len(items)-1].selection
		last.View, last.Search = "page", q.digest()
		next = opaque("page")
		handles[next] = last
	}
	if len(handles) > 0 {
		if err := d.storePage(ctx, handles); err != nil {
			return nil, err
		}
	}
	answer := map[string]any{"inline_query_id": u.inlineID, "is_personal": true, "cache_time": 0, "next_offset": next, "results": results}
	if len(items) == 0 && q.offset == "" {
		answer["button"] = map[string]string{"text": d.locale.text("inlineEmpty"), "start_parameter": deepLinkParameter}
	}
	return []Call{wireCall("answerInlineQuery", answer)}, nil
}

func (d dialog) storePage(ctx context.Context, handles map[string]intent) error {
	// Keep a bounded window for an open composer. New keystrokes must not
	// invalidate the ordinary menu before a result is actually selected.
	if _, err := d.tx.ExecContext(ctx, `
DELETE FROM huetix_telegram_bot.dialog_button WHERE bot_id=$1 AND user_id=$2 AND handle IN
 (SELECT handle FROM huetix_telegram_bot.dialog_button WHERE bot_id=$1 AND user_id=$2 AND left(handle,2)<>'d_'
  ORDER BY expires_at DESC,handle OFFSET 250)`, d.botID, d.update.User); err != nil {
		return err
	}
	raw, err := json.Marshal(handles)
	if err != nil {
		return err
	}
	_, err = d.tx.ExecContext(ctx, `
INSERT INTO huetix_telegram_bot.dialog_button(bot_id,user_id,epoch,handle,intent,expires_at)
SELECT $1,$2,$3,k,v,statement_timestamp()+interval '3 minutes' FROM jsonb_each($4::jsonb) AS page(k,v)`, d.botID, d.update.User, d.epoch, string(raw))
	return err
}
