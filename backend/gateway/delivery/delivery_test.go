package delivery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func demo(site string) (Snapshot, SigningKey) {
	return Snapshot{ProjectID: "site-" + site, TradeID: "t-" + site, OrderID: "demo-42", Destination: "https://merchant-" + strings.ToLower(site) + ".example/paid", KeyRef: "merchant", KeyVersion: "v1", USD: "12.30", USDT: "12.31", Recipient: "0x" + strings.Repeat(map[string]string{"A": "11", "B": "22"}[site], 20)}, SigningKey{ProjectID: "site-" + site, Ref: "merchant", Version: "v1", Secret: []byte("test-" + site + "-v1")}
}

var txID = "0x" + strings.Repeat("ab", 32)

func TestWireProjectKeyAndAmounts(t *testing.T) {
	s, k := demo("A")
	m, err := Freeze(s, txID, k)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(m.Body, &fields); err != nil {
		t.Fatal(err)
	}
	// Golden generated independently using tests/pilot/epusdt_receiver/receiver.py.
	if len(fields) != 8 || string(fields["amount"]) != "12.3" || string(fields["actual_amount"]) != "\"12.31\"" || string(fields["signature"]) != "\"1ad8b57ded361dd2e04a7d0294a62d08\"" {
		t.Fatal("wire differs from merchant golden")
	}
	for _, mut := range []func(*SigningKey){func(k *SigningKey) { k.ProjectID = "site-B" }, func(k *SigningKey) { k.Ref = "new" }, func(k *SigningKey) { k.Version = "v2" }, func(k *SigningKey) { k.Secret = []byte("   ") }} {
		cp := k
		mut(&cp)
		if _, err := Freeze(s, txID, cp); err == nil {
			t.Fatal("accepted incorrect key scope")
		}
	}
	for _, bad := range []string{"0", "1e0", "01.2", "-1", "0.0000000000000000001"} {
		cp := s
		cp.USDT = bad
		if _, err := Freeze(cp, txID, k); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}
func TestURLAndPublicAddresses(t *testing.T) {
	for _, raw := range []string{"http://merchant.example/x", "https://user@merchant.example/x", "https://merchant.example/x?secret=1", "https://merchant.example:80/x", "https://127.0.0.1/", "https://[::1]/", "https://merchant.example./", "https://a.example/x#", "https://bad..example/x"} {
		if _, err := destination(raw); err == nil {
			t.Fatal(raw)
		}
	}
	for _, a := range []string{"10.0.0.1", "127.0.0.1", "100.100.100.200", "169.254.169.254", "168.63.129.16", "::1", "fd00::1", "::ffff:127.0.0.1", "2001:db8::1", "::ffff:169.254.169.254"} {
		if publicIP(netip.MustParseAddr(a)) {
			t.Fatal(a)
		}
	}
	if !publicIP(netip.MustParseAddr("8.8.8.8")) || !publicIP(netip.MustParseAddr("2606:4700:4700::1111")) {
		t.Fatal("public IPs refused")
	}
}

type testQueue struct {
	q      []Lease
	states map[string]Result
	last   []Result
}

func (q *testQueue) ClaimDue(_ context.Context, _ time.Duration) (Lease, bool, error) {
	for i, l := range q.q {
		if q.states[l.EventID] != ACK {
			q.q[i].Attempt++
			q.q[i].Token = fmt.Sprint(q.q[i].Attempt)
			return q.q[i], true, nil
		}
	}
	return Lease{}, false, nil
}
func (q *testQueue) Finish(_ context.Context, l Lease, r Result, wait time.Duration) error {
	for _, saved := range q.q {
		if saved.EventID == l.EventID && saved.Token == l.Token {
			if (r == ACK) != (wait == 0) {
				return ErrLease
			}
			q.states[l.EventID] = r
			q.last = append(q.last, r)
			return nil
		}
	}
	return ErrLease
}

type localSend map[string]*httptest.Server

func (l localSend) Send(ctx context.Context, m Message) Result {
	srv := l[m.Destination]
	if srv == nil {
		return PolicyFailure
	}
	m.Destination = srv.URL
	return post(ctx, m, srv.Client().Transport.(*http.Transport))
}

// Each merchant has its own durable SQLite DB and independent compatible
// receiver. Each invocation is a new process reopening the on-disk DB and
// checking the REAL fixture signature and restoring credit/receipt history.
const pyMerchant = `import json,runpy,sys
f=runpy.run_path(sys.argv[1]);db,site,mode,order_id=sys.argv[2:6]
char={'A':'11','B':'22'}[site]
new=not __import__('pathlib').Path(db).exists()
r=f['MerchantReceiver'](__import__('pathlib').Path(db),{'site-'+site:{'v1':'test-'+site+'-v1','v2':'rotated-key'}})
if new: r.register(f['OrderExpectation']('site-'+site,'t-'+site,order_id,'0x'+char*20,'v1','fixed','12.30','12.31','1','usdt.bep20',56,'0x55d398326f99059ff775485246999027b3197955',18))
if mode=='paid': print(r.receive('site-'+site,sys.stdin.buffer.read()))
else: print(len(r.credits('site-'+site)),r.received_count('site-'+site))
`

type merchant struct {
	url                       *httptest.Server
	db, site, script, orderID string
	mu                        sync.Mutex
	bodies                    [][32]byte
}

func (m *merchant) run(mode string, body []byte) (string, error) {
	cmd := exec.Command("python3", "-IB", "-c", pyMerchant, m.script, m.db, m.site, mode, m.orderID)
	cmd.Stdin = bytes.NewReader(body)
	b, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(b)), err
}
func shop(t *testing.T, site string) *merchant { return shopForOrder(t, site, "demo-42") }
func shopForOrder(t *testing.T, site, orderID string) *merchant {
	t.Helper()
	p, err := filepath.Abs("../../../tests/pilot/epusdt_receiver/receiver.py")
	if err != nil {
		t.Fatal(err)
	}
	m := &merchant{db: filepath.Join(t.TempDir(), "merchant.db"), site: site, script: p, orderID: orderID}
	m.url = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 4097))
		if err != nil || len(raw) > 4096 || r.Method != "POST" {
			http.Error(w, "invalid", 400)
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		out, err := m.run("paid", raw)
		if err != nil || out != "200" {
			w.WriteHeader(400)
			return
		}
		m.bodies = append(m.bodies, sha256.Sum256(raw))
		if len(m.bodies) == 1 {
			c, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = c.Close()
			}
			return
		}
		w.WriteHeader(200)
	}))
	t.Cleanup(m.url.Close)
	return m
}
func (m *merchant) assert(t *testing.T, n int, counts string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	out, err := m.run("counts", nil)
	if err != nil || out != counts || len(m.bodies) != n {
		t.Fatalf("%s: requests=%d, credit/receipts=%q, err=%v", m.site, len(m.bodies), out, err)
	}
	for i := 1; i < n; i++ {
		if m.bodies[i] != m.bodies[0] {
			t.Fatal("changed signed bytes during retry")
		}
	}
}
func TestFrozenBodyLostACKRestartTwoIndependentMerchants(t *testing.T) {
	a, b := shop(t, "A"), shop(t, "B")
	sa, ka := demo("A")
	sb, kb := demo("B")
	ma, err := Freeze(sa, txID, ka)
	if err != nil {
		t.Fatal(err)
	}
	mb, err := Freeze(sb, txID, kb)
	if err != nil {
		t.Fatal(err)
	}
	// Queue fake is only a consumer test: durable PG admission/lease has a
	// separate integration test; merchant credits here are real SQLite TXs.
	q := &testQueue{states: make(map[string]Result), q: []Lease{{EventID: "A-paid", Message: ma}}}
	ls := localSend{sa.Destination: a.url, sb.Destination: b.url}
	step := func(want Result) {
		t.Helper()
		w := Worker{Queue: q, Sender: ls}
		ok, err := w.Step(context.Background())
		if err != nil || !ok || q.last[len(q.last)-1] != want {
			t.Fatalf("step: worked=%t result=%v err=%v", ok, q.last, err)
		}
	}
	step(TransportFailure)
	a.assert(t, 1, "1 1")
	b.assert(t, 0, "0 0")
	// Rotate active config after the first financial outcome; retries only get
	// the frozen message and never consult these new settings.
	ka.Version = "v2"
	ka.Secret = []byte("rotated-key")
	sa.Destination = sb.Destination
	step(ACK)
	a.assert(t, 2, "1 1")
	b.assert(t, 0, "0 0")
	q.q = append(q.q, Lease{EventID: "B-paid", Message: mb})
	step(TransportFailure)
	step(ACK)
	b.assert(t, 2, "1 1")
	a.assert(t, 2, "1 1")
}
func TestRedirectsAndFalseACK(t *testing.T) {
	calls := 0
	next := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	defer next.Close()
	for _, code := range []int{204, 307, 500} {
		s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", next.URL)
			w.WriteHeader(code)
		}))
		got := post(context.Background(), Message{Destination: s.URL, Body: []byte("{}")}, s.Client().Transport.(*http.Transport))
		s.Close()
		if got != Rejected {
			t.Fatal(code, got)
		}
	}
	if calls != 0 {
		t.Fatal("followed redirect")
	}
}

func TestExternalIDCompatibilityWithIssuanceAndReceiver(t *testing.T) {
	const id = "item=7&batch=42"
	s, k := demo("A")
	s.OrderID = id
	m, err := Freeze(s, txID, k)
	if err != nil {
		t.Fatal(err)
	}
	// Independent Python receiver.epusdt_signature over the original id.
	want := `{"actual_amount":"12.31","amount":12.3,"block_transaction_id":"` + txID + `","order_id":"item=7\u0026batch=42","signature":"3e800dbb29096575007a4028e9626967","status":2,"token":"` + s.Recipient + `","trade_id":"t-A"}`
	if string(m.Body) != want {
		t.Fatal("changed wire bytes or signature")
	}
	var order struct {
		OrderID string `json:"order_id"`
	}
	if err := json.Unmarshal(m.Body, &order); err != nil || order.OrderID != id {
		t.Fatal("lost original order_id")
	}
	a := shopForOrder(t, "A", id)
	for i := 0; i < 2; i++ {
		if got, err := a.run("paid", m.Body); err != nil || got != "200" {
			t.Fatalf("receipt %q %v", got, err)
		}
	}
	a.assert(t, 0, "1 1")
	s.OrderID = "item=8&batch=42"
	other, err := Freeze(s, txID, k)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := a.run("paid", other.Body); err != nil || got != "409" {
		t.Fatal("wrong external ID accepted", got, err)
	}
	a.assert(t, 0, "1 1")
	for _, v := range []string{"", " leading", "trailing ", "a\nb", string([]byte{0xff}), strings.Repeat("é", 65)} {
		if externalOrderID(v) {
			t.Fatalf("malformed issuance ID accepted: %q", v)
		}
	}
	if !externalOrderID(strings.Repeat("é", 64)) {
		t.Fatal("128-byte valid ID refused")
	}
}

func TestPinnedDialFallsBackOnlyBeforeHTTP(t *testing.T) {
	const addr = "shop.example:443"
	a := netip.MustParseAddr("2606:4700:4700::1111")
	b := netip.MustParseAddr("::ffff:8.8.8.8")
	if pins, ok := checkedIPs([]netip.Addr{a, netip.MustParseAddr("::ffff:127.0.0.1"), b}); ok || pins != nil {
		t.Fatal("mixed unsafe DNS answers allowed")
	}
	pins, ok := checkedIPs([]netip.Addr{a, a, b})
	if !ok || len(pins) != 2 {
		t.Fatal("no approved pair")
	}
	var reached []string
	left, right := net.Pipe()
	defer right.Close()
	call := pinnedDial(addr, pins, func(ctx context.Context, n, target string) (net.Conn, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("unbounded dial")
		}
		reached = append(reached, n+" "+target)
		if len(reached) == 1 {
			return nil, errors.New("unreachable")
		}
		return left, nil
	})
	if _, err := call(context.Background(), "tcp", "other.example:443"); err == nil || len(reached) != 0 {
		t.Fatal("changed host allowed")
	}
	c, err := call(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if strings.Join(reached, ",") != "tcp6 [2606:4700:4700::1111]:443,tcp4 8.8.8.8:443" {
		t.Fatalf("unexpected dial targets %v", reached)
	}
}
