//go:build linux && huetix_sdk_paid_v1_sqlite_witness

package merchant

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	paidV1LabHost = "merchant-sqlite.example.test"
	paidV1LabPath = "/paid/huetix-v1"
	paidV1LabB    = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// Test-only independent merchant DB. Use the same ordinary transaction
// boundary as the TS acceptance, but separate one exact receipt from its
// one credit. No new Go module, app schema, driver, or library behavior.
const paidV1SQLiteProgram = `
import hashlib,json,os,sqlite3,sys
from pathlib import Path
if sys.version_info < (3,11) or sqlite3.sqlite_version_info < (3,37,0):
    raise SystemExit(31)
op, dbfile = sys.argv[1:]
p=Path(dbfile)
if not p.is_absolute() or p.name!="synthetic-merchant.db" or p.parent.resolve(strict=True)!=p.parent or p.is_symlink():
    raise SystemExit(32)
os.umask(0o077)
if op=="seed" and p.exists() or op!="seed" and not p.is_file():
    raise SystemExit(33)
db=sqlite3.connect(dbfile, timeout=4, isolation_level=None)
try:
    db.execute("PRAGMA foreign_keys=ON")
    db.execute("PRAGMA synchronous=FULL")
    if op=="seed":
        if db.execute("PRAGMA journal_mode=WAL").fetchone()[0]!="wal":
            raise RuntimeError("fixture journal mode")
        c=json.load(sys.stdin)
        e=c["Event"]
        db.executescript("""
          CREATE TABLE saved(project TEXT NOT NULL,trade TEXT NOT NULL,external TEXT NOT NULL,key_version INTEGER NOT NULL,
             recipient TEXT NOT NULL,usd TEXT NOT NULL,usdt TEXT NOT NULL,PRIMARY KEY(project,trade)) STRICT;
          CREATE TABLE receipt(project TEXT NOT NULL,trade TEXT NOT NULL,frozen TEXT NOT NULL,
             PRIMARY KEY(project,trade),FOREIGN KEY(project,trade) REFERENCES saved(project,trade)) STRICT;
          CREATE TABLE credit_effect(project TEXT NOT NULL,trade TEXT NOT NULL,kind TEXT NOT NULL CHECK(kind='paid'),
             PRIMARY KEY(project,trade,kind),FOREIGN KEY(project,trade) REFERENCES receipt(project,trade)) STRICT;
        """)
        db.execute("INSERT INTO saved VALUES(?,?,?,?,?,?,?)",
          (e["ProjectID"],e["TradeID"],e["ExternalOrderID"],c["KeyVersion"],c["Recipient"],c["USD"],c["USDT"]))
        print("{}")
    elif op=="commit":
        c=json.load(sys.stdin)
        e=c["Event"]; k=(e["ProjectID"],e["TradeID"])
        canonical=json.dumps(c,sort_keys=True,separators=(",",":"))
        db.execute("BEGIN IMMEDIATE")
        try:
            binding=db.execute("SELECT external,key_version,recipient,usd,usdt FROM saved WHERE project=? AND trade=?",k).fetchone()
            if binding!=(e["ExternalOrderID"],c["KeyVersion"],c["Recipient"],c["USD"],c["USDT"]):
                raise RuntimeError("saved terms differ")
            seen=db.execute("SELECT frozen FROM receipt WHERE project=? AND trade=?",k).fetchone()
            if seen is None:
                db.execute("INSERT INTO receipt VALUES(?,?,?)",(*k,canonical))
                db.execute("INSERT INTO credit_effect VALUES(?,?,'paid')",k)
                kind=1
            elif seen==(canonical,):
                kind=2
            else:
                raise RuntimeError("different exact wire")
            if db.execute("SELECT count(*) FROM credit_effect WHERE project=? AND trade=? AND kind='paid'",k).fetchone()!=(1,):
                raise RuntimeError("no single effect")
            db.execute("COMMIT")
        except BaseException:
            if db.in_transaction: db.execute("ROLLBACK")
            raise
        seen=db.execute("SELECT frozen FROM receipt WHERE project=? AND trade=?",k).fetchone()
        n=db.execute("SELECT count(*) FROM credit_effect WHERE project=? AND trade=? AND kind='paid'",k).fetchone()[0]
        if seen!=(canonical,) or n!=1:
            raise RuntimeError("uncertain readback")
        print(json.dumps({"Credit":json.loads(seen[0]),"Kind":kind,"EffectCount":n},separators=(",",":")))
    elif op=="audit":
        projectA,projectB=json.load(sys.stdin)
        query="SELECT count(*) FROM credit_effect WHERE project=?"
        a=db.execute(query,(projectA,)).fetchone()[0]
        b=db.execute(query,(projectB,)).fetchone()[0]
        total=db.execute("SELECT count(*) FROM credit_effect").fetchone()[0]
        receipts=db.execute("SELECT frozen FROM receipt ORDER BY project,trade").fetchall()
        if len(receipts)!=1 or a!=1 or b!=0 or total!=1:
            raise RuntimeError("wrong effect scope or count")
        print(json.dumps({"Credit":json.loads(receipts[0][0]),"A":a,"B":b,"Total":total}))
    else:
        raise RuntimeError("unexpected operation")
finally:
    db.close()
`

type paidV1LabPipe struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (l *paidV1LabPipe) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *paidV1LabPipe) Close() error { l.once.Do(func() { close(l.done) }); return nil }
func (l *paidV1LabPipe) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 443} // descriptive only; never bind/dial TCP
}

func paidV1LabHTTPS(t *testing.T, h http.Handler) *http.Client {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal("synthetic TLS key")
	}
	now := time.Now()
	template := &x509.Certificate{SerialNumber: big.NewInt(1337), DNSNames: []string{paidV1LabHost},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), BasicConstraintsValid: true,
		IsCA: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal("synthetic TLS certificate")
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal("synthetic TLS trust")
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	l := &paidV1LabPipe{conns: make(chan net.Conn), done: make(chan struct{})}
	tlsServer := &tls.Config{MinVersion: tls.VersionTLS12,
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 4 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 12 * time.Second, MaxHeaderBytes: 8192}
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Serve(tls.NewListener(l, tlsServer)) }()
	tport := &http.Transport{DisableKeepAlives: true, TLSHandshakeTimeout: 4 * time.Second,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool, ServerName: paidV1LabHost},
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if network != "tcp" || addr != paidV1LabHost+":443" {
				return nil, errors.New("outside synthetic callback endpoint")
			}
			server, client := net.Pipe()
			select {
			case l.conns <- server:
				return client, nil
			case <-l.done:
			case <-ctx.Done():
			}
			_ = client.Close()
			_ = server.Close()
			return nil, errors.New("synthetic link canceled")
		},
	}
	t.Cleanup(func() {
		tport.CloseIdleConnections()
		_ = srv.Close()
		_ = l.Close()
		select {
		case e := <-stopped:
			if !errors.Is(e, http.ErrServerClosed) && !errors.Is(e, net.ErrClosed) {
				t.Error("synthetic TLS server cleanup")
			}
		case <-time.After(3 * time.Second):
			t.Error("synthetic TLS listener did not stop")
		}
	})
	return &http.Client{Transport: tport, Timeout: 14 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return errors.New("synthetic callback redirect refused")
	}}
}

func paidSQLiteStore(t *testing.T, program string) func(context.Context, string, any, any) error {
	t.Helper()
	py := os.Getenv("HUETIX_SDK_PAID_V1_SQLITE_PYTHON")
	wantSHA := os.Getenv("HUETIX_SDK_PAID_V1_SQLITE_PYTHON_SHA256")
	if !filepath.IsAbs(py) || filepath.Clean(py) != py || len(wantSHA) != 64 {
		t.Fatal("exact separately admitted SDK SQLite stdlib Python executable required")
	}
	resolved, err := filepath.EvalSymlinks(py)
	file, statErr := os.Lstat(py)
	if err != nil || resolved != py || statErr != nil || !file.Mode().IsRegular() || file.Size() > 64<<20 {
		t.Fatal("unqualified SDK SQLite fixture executable path")
	}
	raw, err := os.ReadFile(py)
	if err != nil {
		t.Fatal("cannot read admitted SDK SQLite fixture executable")
	}
	digest := sha256.Sum256(raw)
	if hex.EncodeToString(digest[:]) != wantSHA {
		t.Fatal("SDK SQLite fixture Python image bytes differ")
	}
	db := filepath.Join(t.TempDir(), "synthetic-merchant.db")
	return func(run context.Context, op string, in, out any) error {
		run, stop := context.WithTimeout(run, 6*time.Second)
		defer stop()
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(run, py, "-I", "-B", "-c", program, op, db)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + filepath.Dir(db), "LC_ALL=C", "TZ=UTC"}
		cmd.Stdin = bytes.NewReader(data)
		cmd.Stderr = io.Discard
		bytes, err := cmd.Output()
		if err != nil || len(bytes) > 4096 {
			return errors.New("synthetic SQLite command did not confirm")
		}
		return json.Unmarshal(bytes, out)
	}
}

func TestPaidV1ConcurrentExactHTTPSReplayAfterUnknownSQLiteCommit(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 32*time.Second)
	defer cancel()
	sqlite := paidSQLiteStore(t, paidV1SQLiteProgram)
	binding := stockPaidV1Binding()
	expect := PaidV1Credit{Event: PaidV1Event{ProjectID: binding.ProjectID,
		TradeID: binding.Saved.TradeID, ExternalOrderID: binding.Saved.ExternalOrderID,
		TxHash: "0x" + strings.Repeat("ab", 32), WireSHA256: stockPaidV1SHA}, KeyVersion: binding.KeyVersion,
		Recipient: binding.Saved.Address, USD: binding.Saved.Money, USDT: binding.Saved.Amount}
	var noop struct{}
	if err := sqlite(ctx, "seed", expect, &noop); err != nil {
		t.Fatal("exact fresh SQLite merchant fixture not available")
	}
	newEndpoint := func(project string, commit PaidV1Commit) *http.Client {
		t.Helper()
		h, err := NewPaidV1Handler(PaidV1HandlerConfig{HTTPSAuthority: paidV1LabHost, Path: paidV1LabPath,
			ProjectID: project, LookupSaved: func(_ context.Context, p, hint string) (PaidV1Binding, error) {
				if p != project || hint != binding.Saved.TradeID {
					return PaidV1Binding{}, errors.New("no synthetic order")
				}
				// Negative B deliberately verifies that a mis-scoped reader
				// cannot pass the adapter's independent configured A/B check.
				return binding, nil
			}, CommitPaid: commit})
		if err != nil {
			t.Fatal("synthetic stock callback config")
		}
		return paidV1LabHTTPS(t, h)
	}
	deliver := func(c *http.Client, body string) (int, error) {
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+paidV1LabHost+paidV1LabPath, strings.NewReader(body))
		if err != nil {
			return 0, err
		}
		r.Header.Set("Content-Type", "application/json")
		resp, err := c.Do(r)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, 1))
		if err != nil || len(b) != 0 || resp.Header.Get("Cache-Control") != "no-store" || resp.TLS == nil ||
			!resp.TLS.HandshakeComplete || len(resp.TLS.VerifiedChains) == 0 || resp.TLS.ServerName != paidV1LabHost {
			return 0, errors.New("wrong synthetic HTTPS receipt")
		}
		return resp.StatusCode, nil
	}
	require := func(c *http.Client, body string, status int) {
		t.Helper()
		if got, err := deliver(c, body); err != nil || got != status {
			t.Fatalf("direct synthetic HTTPS status=%d expected=%d err=%v", got, status, err)
		}
	}
	commit := func(run context.Context, c PaidV1Credit) (PaidV1CommitReceipt, error) {
		var r PaidV1CommitReceipt
		err := sqlite(run, "commit", c, &r)
		return r, err
	}
	lostAfterConfirmed := make(chan struct{}, 1)
	var markLostAfterConfirmed sync.Once
	lost := newEndpoint(binding.ProjectID, func(run context.Context, c PaidV1Credit) (PaidV1CommitReceipt, error) {
		r, err := commit(run, c) // actual process commits, reads back, and closes SQLite
		if err != nil || r.Kind != PaidV1CommitNew || r.Credit != expect || r.EffectCount != 1 {
			return PaidV1CommitReceipt{}, errors.New("synthetic first effect did not commit as expected")
		}
		markLostAfterConfirmed.Do(func() { lostAfterConfirmed <- struct{}{} })
		return PaidV1CommitReceipt{}, errors.New("simulated loss of the durable SQLite result for the Go handler")
	})
	type audit struct {
		Credit      PaidV1Credit
		A, B, Total int
	}
	assertOne := func() {
		t.Helper()
		var a audit
		if err := sqlite(ctx, "audit", []string{binding.ProjectID, paidV1LabB}, &a); err != nil ||
			a.A != 1 || a.B != 0 || a.Total != 1 || a.Credit != expect {
			t.Fatal("the fresh readback is not one exact A credit and zero B")
		}
	}
	require(lost, stockPaidV1Golden, http.StatusServiceUnavailable)
	select {
	case <-lostAfterConfirmed:
	default:
		t.Fatal("first HTTPS 503 did not follow deliberately discarding the exact committed SQLite result")
	}
	assertOne()

	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	replayed := make(chan PaidV1CommitKind, 2)
	fresh := newEndpoint(binding.ProjectID, func(run context.Context, c PaidV1Credit) (PaidV1CommitReceipt, error) {
		select {
		case entered <- struct{}{}:
		case <-run.Done():
			return PaidV1CommitReceipt{}, run.Err()
		}
		select {
		case <-release:
		case <-run.Done():
			return PaidV1CommitReceipt{}, run.Err()
		}
		r, err := commit(run, c) // two separate Python processes, one real SQLite file
		if err == nil {
			replayed <- r.Kind
		}
		return r, err
	})
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			s, err := deliver(fresh, stockPaidV1Golden)
			if err == nil && s != http.StatusOK {
				err = fmt.Errorf("exact replay returned %d instead of 200", s)
			}
			results <- err
		}()
	}
	for i := 0; i < 2; i++ {
		select {
		case <-entered:
		case <-ctx.Done():
			close(release)
			t.Fatal("both independent HTTPS callbacks did not reach the merchant transaction boundary")
		}
	}
	close(release)
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
		if len(replayed) == 0 || <-replayed != PaidV1CommitExactReplay {
			t.Fatal("successful HTTPS replay did not return an existing committed effect")
		}
	}
	plain := newEndpoint(binding.ProjectID, commit)
	require(plain, " "+stockPaidV1Golden, http.StatusServiceUnavailable)
	foreignCommit := make(chan struct{}, 1)
	foreign := newEndpoint(paidV1LabB, func(run context.Context, c PaidV1Credit) (PaidV1CommitReceipt, error) {
		foreignCommit <- struct{}{}
		return commit(run, c)
	})
	require(foreign, stockPaidV1Golden, http.StatusNotFound)
	if len(foreignCommit) != 0 {
		t.Fatal("foreign B reached the merchant transaction")
	}
	assertOne()
	t.Log("PASS GO_SDK_V1_DIRECT_TLS_TWO_SQLITE_EXACT_REPLAYS_ONE_A_ZERO_B")
}
