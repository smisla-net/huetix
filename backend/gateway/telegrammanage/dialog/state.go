package dialog

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
)

//go:embed schema.sql
var Schema string

type session struct {
	projectID  string
	revision   int64
	prompt     string
	preference language
}

type intent struct {
	View      string   `json:"view"`
	ProjectID string   `json:"project_id,omitempty"`
	Revision  int64    `json:"revision,omitempty"`
	Search    string   `json:"search,omitempty"`
	Page      int      `json:"page,omitempty"`
	OrderID   string   `json:"order_id,omitempty"`
	Days      int      `json:"days,omitempty"`
	Amount    string   `json:"amount,omitempty"`
	IssueID   string   `json:"issue_id,omitempty"`
	Language  language `json:"language,omitempty"`
}

func (s session) view(view string) intent {
	return intent{View: view, ProjectID: s.projectID, Revision: s.revision}
}

type dialog struct {
	tx        *sql.Tx
	directory Directory
	botID     int64
	epoch     int64
	update    update
	locale    language
}

func (d dialog) loadSession(ctx context.Context) (session, error) {
	var s session
	var state string
	err := d.tx.QueryRowContext(ctx, `
SELECT selected_project, selected_revision, prompt
FROM huetix_telegram_bot.dialog_session
WHERE bot_id=$1 AND user_id=$2 AND epoch=$3`, d.botID, d.update.User, d.epoch).
		Scan(&s.projectID, &s.revision, &state)
	s.prompt, s.preference = unpackSessionPrompt(state)
	return s, err
}

func (d dialog) start(ctx context.Context) error {
	_, err := d.tx.ExecContext(ctx, `
INSERT INTO huetix_telegram_bot.dialog_session(bot_id,user_id,epoch)
VALUES ($1,$2,$3)
ON CONFLICT (bot_id,user_id) DO UPDATE
SET epoch=EXCLUDED.epoch, selected_project='', selected_revision=0, prompt=''
WHERE dialog_session.epoch <> EXCLUDED.epoch`,
		d.botID, d.update.User, d.epoch)
	return err
}

func (d dialog) saveSession(ctx context.Context, s session) error {
	_, err := d.tx.ExecContext(ctx, `
UPDATE huetix_telegram_bot.dialog_session
SET selected_project=$4, selected_revision=$5, prompt=$6
WHERE bot_id=$1 AND user_id=$2 AND epoch=$3`,
		d.botID, d.update.User, d.epoch, s.projectID, s.revision, packSessionPrompt(s.prompt, s.preference))
	return err
}

func (d dialog) loadButton(ctx context.Context) (intent, error) {
	var raw []byte
	err := d.tx.QueryRowContext(ctx, `
SELECT intent FROM huetix_telegram_bot.dialog_button
WHERE bot_id=$1 AND user_id=$2 AND epoch=$3 AND handle=$4
  AND expires_at>clock_timestamp()`,
		d.botID, d.update.User, d.epoch, d.update.CallbackHandle).Scan(&raw)
	if err != nil {
		return intent{}, err
	}
	var i intent
	if json.Unmarshal(raw, &i) != nil {
		return intent{}, errors.New("telegram_dialog_invalid_intent")
	}
	return i, nil
}

func (d dialog) clearButtons(ctx context.Context) error {
	_, err := d.tx.ExecContext(ctx, `
DELETE FROM huetix_telegram_bot.dialog_button WHERE bot_id=$1 AND user_id=$2`, d.botID, d.update.User)
	return err
}

func (d dialog) addButton(ctx context.Context, i intent) (string, error) {
	var random [16]byte
	rand.Read(random[:])
	handle := "d_" + base64.RawURLEncoding.EncodeToString(random[:])
	raw, err := json.Marshal(i)
	if err != nil {
		return "", err
	}
	_, err = d.tx.ExecContext(ctx, `
INSERT INTO huetix_telegram_bot.dialog_button(bot_id,user_id,epoch,handle,intent,expires_at)
VALUES ($1,$2,$3,$4,$5,clock_timestamp() + interval '15 minutes')`,
		d.botID, d.update.User, d.epoch, handle, string(raw))
	return handle, err
}

type invoiceRecord struct {
	id     string
	amount string
}

func (d dialog) rememberLink(ctx context.Context, s session, i invoiceRecord) error {
	_, err := d.tx.ExecContext(ctx, `
INSERT INTO huetix_telegram_bot.dialog_last_link(bot_id,user_id,project_id,epoch,grant_revision,intent_id,amount_usd)
VALUES ($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT (bot_id,user_id,project_id) DO UPDATE
SET epoch=EXCLUDED.epoch, grant_revision=EXCLUDED.grant_revision,
    intent_id=EXCLUDED.intent_id, amount_usd=EXCLUDED.amount_usd`,
		d.botID, d.update.User, s.projectID, d.epoch, s.revision, i.id, i.amount)
	return err
}

func (d dialog) lastLink(ctx context.Context, p Project) (invoiceRecord, error) {
	var i invoiceRecord
	err := d.tx.QueryRowContext(ctx, `
SELECT intent_id,amount_usd FROM huetix_telegram_bot.dialog_last_link
WHERE bot_id=$1 AND user_id=$2 AND project_id=$3 AND epoch=$4 AND grant_revision=$5`,
		d.botID, d.update.User, p.ID, d.epoch, p.Revision).Scan(&i.id, &i.amount)
	if errors.Is(err, sql.ErrNoRows) {
		return invoiceRecord{}, nil
	}
	return i, err
}
