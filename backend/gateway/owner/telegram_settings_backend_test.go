package owner

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/telegramsettings"
)

func TestTelegramSettingsBackendEnforcesOwnedScope(t *testing.T) {
	ctx := context.Background()
	db, tx := new(sql.DB), new(sql.Tx)
	const project = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const user = "alice"
	const token = "1234:synthetic_token_for_adapter_fixture"
	var state, _ = telegramsettings.New(project)
	var readErr, saveErr error
	var writes, reads int
	var lastDB telegramsettings.DBTX
	var saveTx *sql.Tx
	var opaque *telegramsettings.SealedCredential
	ctr := TelegramSettingsStore{
		LoadOwned: func(_ context.Context, runner telegramsettings.DBTX, id, actor string) (telegramsettings.Snapshot, error) {
			if id != project || actor != user {
				t.Fatal("read received unexpected scope", id, actor)
			}
			reads++
			lastDB = runner
			return state, readErr
		},
		SaveOwned: func(_ context.Context, runner *sql.Tx, id, actor string, rev int64, next telegramsettings.Snapshot, sealed *telegramsettings.SealedCredential) error {
			if id != project || actor != user || rev != state.Revision || next.ProjectID != project {
				t.Fatal("write received unexpected scope", id, actor)
			}
			writes++
			saveTx = runner
			opaque = sealed
			return saveErr
		},
	}
	global := telegramsettings.Bot{Mode: telegramsettings.Global, ID: 999, Generation: 10}
	vault, e := telegramsettings.NewVault(bytes.Repeat([]byte{4}, 32))
	if e != nil {
		t.Fatal(e)
	}
	backend, e := NewTelegramSettingsBackend(db, ctr, user, global, vault)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = backend.Read(ctx, project, "other"); !errors.Is(e, ErrNotFound) || reads != 0 {
		t.Fatal("other principal can reach read", reads, e)
	}
	readErr = telegramsettings.ErrNotFound
	if _, e = backend.Read(ctx, project, user); !errors.Is(e, ErrNotFound) || lastDB != db {
		t.Fatal("scope read", e)
	}
	if _, e = backend.Replace(ctx, tx, project, TelegramProjectUpdate{}); !errors.Is(e, ErrNotFound) || lastDB != tx || writes != 0 {
		t.Fatal("scope write/read", e)
	}
	readErr = nil
	view, e := backend.Read(ctx, project, user)
	if e != nil || view.Revision != 0 || !view.BotConfigured || view.BotMode != telegramsettings.Global || len(view.Destinations) != 0 {
		t.Fatal(view, e)
	}
	zero, raw := int64(0), token
	u := TelegramProjectUpdate{Revision: &zero, BotMode: telegramsettings.Project, BotToken: &raw, Destinations: []TelegramDestinationInput{
		{ID: "orders", ChatID: "-1001234", TopicID: "12", Locale: "ru", InvoiceCreated: true},
	}}
	view, e = backend.Replace(ctx, tx, project, u)
	if e != nil || saveTx != tx || view.Revision != 1 || opaque == nil || writes != 1 {
		t.Fatal(view, e)
	}
	if view.BotMode != telegramsettings.Project || !view.BotConfigured || len(view.Destinations) != 1 || view.Destinations[0].Active {
		t.Fatal(view)
	}
	wire, _ := json.Marshal(view)
	sealedWire, _ := json.Marshal(opaque)
	if bytes.Contains(wire, []byte(token)) || string(sealedWire) != "null" {
		t.Fatal("credential surfaced in response")
	}
	bad := u
	stale := int64(1)
	bad.Revision = &stale
	if _, e = backend.Replace(ctx, tx, project, bad); !errors.Is(e, ErrTelegramProjectConflict) || writes != 1 {
		t.Fatal("stale update", e)
	}
	saveErr = telegramsettings.ErrNotFound
	if _, e = backend.Replace(ctx, tx, project, u); !errors.Is(e, ErrNotFound) {
		t.Fatal("foreign writes must not expose details", e)
	}
}
