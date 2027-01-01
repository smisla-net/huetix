package checkoutsupport

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"
)

const operatorInboxPageSize = 24

type operatorInboxCursor struct {
	expires time.Time
	trade   string
	ticket  string
}

type operatorInboxItem struct {
	TradeID   string         `json:"trade_id"`
	TicketID  string         `json:"ticket_id"`
	OpenedAt  time.Time      `json:"opened_at"`
	ExpiresAt time.Time      `json:"expires_at"`
	Lifecycle *lifecycleView `json:"lifecycle,omitempty"`
}

type operatorInboxPage struct {
	Items        []operatorInboxItem `json:"items"`
	Before       string              `json:"before,omitempty"`
	ReadReceipts string              `json:"read_receipts,omitempty"`
}

// The cursor is only a sort boundary. A current owner session and project
// policy are required on every page; the cursor is never a guest capability.
func parseOperatorInboxCursor(raw string) (operatorInboxCursor, error) {
	if raw == "" {
		return operatorInboxCursor{}, nil
	}
	if len(raw) != 16+1+18+1+22 {
		return operatorInboxCursor{}, ErrAccess
	}
	micros, err := strconv.ParseInt(raw[:16], 10, 64)
	if err != nil || micros <= 0 || strconv.FormatInt(micros, 10) != raw[:16] ||
		raw[16] != '.' || raw[35] != '.' || !tradePattern.MatchString(raw[17:35]) || !validKey16(raw[36:]) {
		return operatorInboxCursor{}, ErrAccess
	}
	return operatorInboxCursor{expires: time.UnixMicro(micros).UTC(), trade: raw[17:35], ticket: raw[36:]}, nil
}

func inboxItemCursor(item operatorInboxItem) string {
	return strconv.FormatInt(item.ExpiresAt.UnixMicro(), 10) + "." + item.TradeID + "." + item.TicketID
}

func inboxItemBefore(item operatorInboxItem, before operatorInboxCursor) bool {
	if before.expires.IsZero() {
		return true
	}
	if !item.ExpiresAt.Equal(before.expires) {
		return item.ExpiresAt.Before(before.expires)
	}
	if item.TradeID != before.trade {
		return strings.Compare(item.TradeID, before.trade) < 0
	}
	return strings.Compare(item.TicketID, before.ticket) < 0
}

type operatorProjectAuthorization func(context.Context, string) error

type operatorInboxStore interface {
	operatorInbox(context.Context, string, operatorInboxCursor, operatorProjectAuthorization) (operatorInboxPage, error)
}

type operatorLifecycleInboxStore interface {
	operatorLifecycleInbox(context.Context, string, operatorInboxCursor, operatorProjectAuthorization) (operatorInboxPage, error)
}

var _ operatorLifecycleInboxStore = (*PostgresStore)(nil)

var _ operatorInboxStore = (*PostgresStore)(nil)

const pgOperatorInbox = `
SELECT trade_id,ticket_id,opened_at,expires_at
FROM huetix_checkout_support.ticket
WHERE project_id=$1 AND web_epoch=$2 AND expires_at>pg_catalog.statement_timestamp()
 AND (NOT $3::pg_catalog.bool OR (expires_at,trade_id,ticket_id)<
      ($4::pg_catalog.timestamptz,$5::pg_catalog.text,$6::pg_catalog.text))
ORDER BY expires_at DESC,trade_id DESC,ticket_id DESC
LIMIT 25
`

// Select the same bounded page before accessing lifecycle/message indexes.
// All facts in the page use one statement snapshot and one current policy epoch.
const pgOperatorLifecycleInbox = `
WITH page AS MATERIALIZED (
 SELECT project_id,trade_id,ticket_id,opened_at,expires_at
 FROM huetix_checkout_support.ticket
 WHERE project_id=$1 AND web_epoch=$2 AND lifecycle_profile=3
  AND opened_at<=pg_catalog.statement_timestamp() AND expires_at>pg_catalog.statement_timestamp()
  AND (NOT $3::pg_catalog.bool OR (expires_at,trade_id,ticket_id)<
      ($4::pg_catalog.timestamptz,$5::pg_catalog.text,$6::pg_catalog.text))
 ORDER BY expires_at DESC,trade_id DESC,ticket_id DESC
 LIMIT 25
)
SELECT p.trade_id,p.ticket_id,p.opened_at,p.expires_at,
       COALESCE(e.revision,0),COALESCE(e.last_seq,0),COALESCE(m.seq,0),COALESCE(m.author,''),
       (SELECT pg_catalog.count(*) FROM huetix_checkout_support.message c
        WHERE (c.project_id,c.trade_id,c.ticket_id)=(p.project_id,p.trade_id,p.ticket_id))
FROM page p
LEFT JOIN LATERAL (
 SELECT revision,last_seq FROM huetix_checkout_support.ticket_lifecycle e
 WHERE (e.project_id,e.trade_id,e.ticket_id)=(p.project_id,p.trade_id,p.ticket_id)
 ORDER BY revision DESC LIMIT 1
) e ON true
LEFT JOIN LATERAL (
 SELECT seq,author FROM huetix_checkout_support.message m
 WHERE (m.project_id,m.trade_id,m.ticket_id)=(p.project_id,p.trade_id,p.ticket_id)
 ORDER BY seq DESC LIMIT 1
) m ON true
ORDER BY p.expires_at DESC,p.trade_id DESC,p.ticket_id DESC
`

func (s *PostgresStore) operatorLifecycleInbox(ctx context.Context, project string, before operatorInboxCursor,
	authorize operatorProjectAuthorization) (operatorInboxPage, error) {
	if !s.LifecycleV1Ready() {
		return operatorInboxPage{}, ErrAccess
	}
	return s.readOperatorInbox(ctx, project, before, authorize, true)
}

func (s *PostgresStore) operatorInbox(ctx context.Context, project string, before operatorInboxCursor,
	authorize operatorProjectAuthorization) (operatorInboxPage, error) {
	return s.readOperatorInbox(ctx, project, before, authorize, false)
}

func (s *PostgresStore) readOperatorInbox(parent context.Context, project string, before operatorInboxCursor,
	authorize operatorProjectAuthorization, withLifecycle bool) (operatorInboxPage, error) {
	var zero operatorInboxPage
	if parent == nil || authorize == nil || !projectPattern.MatchString(project) {
		return zero, ErrAccess
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true})
	if err != nil {
		return zero, ErrUnavailable
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SET LOCAL search_path TO pg_catalog, pg_temp"); err != nil {
		return zero, ErrUnavailable
	}
	// Same shared policy lock and epoch check as buyer and operator reply.
	// No ticket lock or SELECT of guest_digest/request_key/body is needed.
	if _, err := tx.ExecContext(ctx, pgWebPolicyReadLock, "huetix-support-web-policy-v1:"+project); err != nil {
		return zero, ErrUnavailable
	}
	var epoch int64
	err = tx.QueryRowContext(ctx, pgWebPolicyRead, project).Scan(&epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return zero, ErrAccess
	}
	if err != nil || epoch <= 0 {
		return zero, ErrUnavailable
	}
	if authorize(ctx, project) != nil {
		return zero, ErrAccess
	}
	var cutoff any
	if !before.expires.IsZero() {
		cutoff = before.expires
	}
	query := pgOperatorInbox
	if withLifecycle {
		query = pgOperatorLifecycleInbox
	}
	rows, err := tx.QueryContext(ctx, query, project, epoch, cutoff != nil, cutoff, before.trade, before.ticket)
	if err != nil {
		return zero, ErrUnavailable
	}
	defer rows.Close()
	page := operatorInboxPage{Items: make([]operatorInboxItem, 0, operatorInboxPageSize)}
	if withLifecycle {
		page.ReadReceipts = "unsupported"
	}
	last := before
	for rows.Next() {
		var item operatorInboxItem
		targets := []any{&item.TradeID, &item.TicketID, &item.OpenedAt, &item.ExpiresAt}
		var revision, eventSeq, lastSeq, count int
		var author string
		if withLifecycle {
			targets = append(targets, &revision, &eventSeq, &lastSeq, &author, &count)
		}
		if rows.Scan(targets...) != nil ||
			!item.ExpiresAt.Equal(item.OpenedAt.Add(TicketTTL)) ||
			item.OpenedAt.IsZero() || page.Before != "" {
			return zero, ErrUnavailable
		}
		cursor, err := parseOperatorInboxCursor(inboxItemCursor(item))
		if err != nil || !inboxItemBefore(item, last) {
			return zero, ErrUnavailable
		}
		if len(page.Items) == operatorInboxPageSize {
			page.Before = inboxItemCursor(page.Items[len(page.Items)-1])
			continue
		}
		if withLifecycle {
			view, _, err := planLifecycle(lifecycleCommand{action: "inspect"}, revision, eventSeq, lastSeq, Author(author))
			if err != nil || count != lastSeq {
				return zero, ErrUnavailable
			}
			item.Lifecycle = &view
		}
		item.OpenedAt, item.ExpiresAt = item.OpenedAt.UTC(), item.ExpiresAt.UTC()
		page.Items = append(page.Items, item)
		last = cursor
	}
	if errors.Join(rows.Err(), rows.Close()) != nil {
		return zero, ErrUnavailable
	}
	if withLifecycle && authorize(ctx, project) != nil {
		return zero, ErrAccess
	}
	if tx.Commit() != nil {
		return zero, ErrUnavailable
	}
	return page, nil
}
