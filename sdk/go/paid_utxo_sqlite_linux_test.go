//go:build linux && huetix_sdk_paid_v1_sqlite_witness

package merchant

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"
)

// Independent test merchant. Each operation opens the same temporary DB
// in a fresh process. The callback secret is never sent to SQLite.
const paidUTXOStore = `
import json, sqlite3, sys
op, path = sys.argv[1:]
data = json.load(sys.stdin)
db = sqlite3.connect(path, isolation_level=None)
db.execute("PRAGMA foreign_keys=ON")
try:
    if op=="seed":
        db.executescript("""
        CREATE TABLE saved(project TEXT, trade TEXT, terms TEXT NOT NULL, version INTEGER NOT NULL,
          PRIMARY KEY(project,trade)) STRICT;
        CREATE TABLE receipt(project TEXT, trade TEXT, event TEXT NOT NULL UNIQUE, frozen TEXT NOT NULL,
          PRIMARY KEY(project,trade), FOREIGN KEY(project,trade) REFERENCES saved(project,trade)) STRICT;
        CREATE TABLE effect(project TEXT, trade TEXT, asset TEXT NOT NULL, atoms TEXT NOT NULL,
          PRIMARY KEY(project,trade), FOREIGN KEY(project,trade) REFERENCES receipt(project,trade)) STRICT;
        """)
        for s in data:
            db.execute("INSERT INTO saved VALUES(?,?,?,?)",(s["ProjectID"],s["Saved"]["TradeID"],json.dumps(s["Saved"]),s["KeyVersion"]))
        print("{}")
    elif op=="lookup":
        order,version=db.execute("SELECT terms,version FROM saved WHERE project=? AND trade=?", data).fetchone()
        print(json.dumps({"ProjectID":data[0],"Saved":json.loads(order),"KeyVersion":version}))
    elif op=="commit":
        c=data
        key=c["ProjectID"],c["TradeID"]
        frozen=json.dumps(c,sort_keys=True,separators=(",",":"))
        db.execute("BEGIN IMMEDIATE")
        order,version=db.execute("SELECT terms,version FROM saved WHERE project=? AND trade=?",key).fetchone()
        order=json.loads(order)
        if version!=c["KeyVersion"] or any(c[a]!=order[b] for a,b in (
          ("ExternalOrderID","ExternalOrderID"),("Recipient","Address"),("TradeType","TradeType"),
          ("Network","Network"),("Crypto","Crypto"),("USD","Money"),("Amount","Amount"),("AmountRaw","AmountRaw"))):
            raise ValueError("terms changed")
        row=db.execute("SELECT frozen FROM receipt WHERE project=? AND trade=?",key).fetchone()
        if row is None:
            db.execute("INSERT INTO receipt VALUES(?,?,?,?)",(*key,c["EventID"],frozen))
            db.execute("INSERT INTO effect VALUES(?,?,?,?)",(*key,c["Crypto"],c["AmountRaw"]))
            kind=1
        elif row==(frozen,):
            kind=2
        else:
            raise ValueError("conflicting receipt")
        db.execute("COMMIT")
        got=db.execute("""SELECT r.frozen,e.asset,e.atoms FROM receipt r
          JOIN effect e USING(project,trade) WHERE r.project=? AND r.trade=?""",key).fetchall()
        if got!=[(frozen,c["Crypto"],c["AmountRaw"])]:
            raise ValueError("uncertain effect")
        print(json.dumps({"Credit":json.loads(got[0][0]),"Kind":kind,"EffectCount":len(got)}))
    elif op=="check":
        effects=db.execute("SELECT project,asset,atoms FROM effect ORDER BY trade").fetchall()
        if effects!=[(data,"BTC","500"),(data,"BTC","830"),(data,"LTC","12000000")]:
            raise ValueError("unexpected merchant credits")
        if db.execute("SELECT count(DISTINCT event) FROM receipt").fetchone()!=(3,):
            raise ValueError("unexpected receipts")
        print("{}")
    else:
        raise ValueError("unexpected operation")
finally:
    db.close()
`

func TestPaidUTXOHTTPSDurableOutputs(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	vectors := utxoVectors(t)
	sqlite := paidSQLiteStore(t, paidUTXOStore)
	var saved []PaidUTXOBinding
	for _, v := range vectors {
		b := v.binding
		b.SigningKey = nil
		saved = append(saved, b)
	}
	var empty struct{}
	if err := sqlite(ctx, "seed", saved, &empty); err != nil {
		t.Fatal(err)
	}
	endpoint := func(project string, dropResult bool) *http.Client {
		t.Helper()
		handler, err := NewPaidUTXOHandler(PaidUTXOHandlerConfig{
			HTTPSAuthority: paidV1LabHost, Path: "/utxo", ProjectID: project,
			LookupSaved: func(ctx context.Context, p, trade string) (PaidUTXOBinding, error) {
				var b PaidUTXOBinding
				err := sqlite(ctx, "lookup", []string{p, trade}, &b)
				if b.KeyVersion == 7 {
					b.SigningKey = []byte("fake-merchant-test-key-7")
				}
				return b, err
			},
			CommitPaid: func(ctx context.Context, c PaidUTXOCredit) (PaidUTXOCommitReceipt, error) {
				var receipt PaidUTXOCommitReceipt
				err := sqlite(ctx, "commit", c, &receipt)
				if dropResult && err == nil {
					return PaidUTXOCommitReceipt{}, errors.New("result lost after merchant commit")
				}
				if !dropResult && c.TradeID == vectors[0].binding.Saved.TradeID && receipt.Kind != PaidV1CommitExactReplay {
					return PaidUTXOCommitReceipt{}, errors.New("first effect was not persisted")
				}
				return receipt, err
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return paidV1LabHTTPS(t, handler)
	}
	send := func(client *http.Client, body []byte) int {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+paidV1LabHost+"/utxo", bytes.NewReader(body))
		if err != nil {
			return 0
		}
		req.Header.Set("Content-Type", "application/json")
		response, err := client.Do(req)
		if err != nil {
			return 0
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(response.Body, 1))
		if err != nil || len(raw) != 0 || response.TLS == nil || len(response.TLS.VerifiedChains) == 0 ||
			response.Header.Get("Cache-Control") != "no-store" {
			return 0
		}
		return response.StatusCode
	}
	first := vectors[0].Body
	if got := send(endpoint(utxoOtherProject, false), first); got != 404 {
		t.Fatalf("foreign shop: %d", got)
	}
	if got := send(endpoint(utxoProject, true), first); got != 503 {
		t.Fatalf("unknown commit: %d", got)
	}
	// Reconstruct the entire handler with only the persisted store.
	next := endpoint(utxoProject, false)
	if got := send(next, append([]byte(" "), first...)); got != 503 {
		t.Fatalf("different wire: %d", got)
	}
	if got := send(next, vectors[1].Conflict); got != 503 {
		t.Fatalf("same BTC output for a different trade: %d", got)
	}
	results := make(chan int, 6)
	for _, v := range vectors {
		for i := 0; i < 2; i++ {
			go func(body []byte) { results <- send(next, body) }(v.Body)
		}
	}
	for i := 0; i < 6; i++ {
		if got := <-results; got != 200 {
			t.Fatalf("delivery: %d", got)
		}
	}
	if err := sqlite(ctx, "check", utxoProject, &empty); err != nil {
		t.Fatal(err)
	}
	t.Log("two BTC outputs and one LTC output, three durable effects, unknown commit and concurrent HTTPS replays")
}
