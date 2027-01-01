package ethsource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	a      = "0x1111111111111111111111111111111111111111"
	b      = "0x2222222222222222222222222222222222222222"
	sender = "0x3333333333333333333333333333333333333333"
)

func hash(n int) string    { return fmt.Sprintf("0x%064x", n) }
func word(s string) string { return "0x" + strings.Repeat("0", 24) + s[2:] }

type trip func(*http.Request) (*http.Response, error)

func (t trip) RoundTrip(r *http.Request) (*http.Response, error) { return t(r) }

type fixture struct {
	t      *testing.T
	client *Client
	logs   []wireLog
	rc     wireReceipt
	base   int64
	counts map[string]int
	scopes []Scope
	// Optional raw/malformed response override for one RPC method.
	override func(string, []json.RawMessage) (int, string, bool)
}

func initial(t *testing.T) *fixture {
	t.Helper()
	c, err := New("https://example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, client: c, base: time.Now().Unix() - 40, counts: map[string]int{}, scopes: []Scope{{USDT, a}, {USDC, b}}}
	makeLog := func(contract, to string, ordinal int) wireLog {
		return wireLog{contract, hash(110000), hash(99), hash(2), "0x2", "0x6", tag(int64(ordinal + 8)), []string{Transfer, word(sender), word(to)}, json.RawMessage("false")}
	}
	other := makeLog(sender, a, 0)
	other.Topics = []string{hash(122)}
	usdt := makeLog(USDT, a, 1)
	usdc := makeLog(USDC, b, 2)
	cross := makeLog(USDC, a, 3)
	f.rc = wireReceipt{hash(99), hash(2), "0x2", "0x6", "0x1", []wireLog{other, usdt, usdc, cross}}
	f.logs = []wireLog{cross, usdc, usdt, usdt} // exact duplicate and noncanonical response order
	c.http.Transport = trip(f.serve)
	return f
}
func (f *fixture) header(i int) Header { return Header{int64(i), hash(i), f.base + int64(i)*2} }
func (f *fixture) serve(req *http.Request) (*http.Response, error) {
	f.t.Helper()
	var request struct {
		Method string
		Params []json.RawMessage
	}
	if e := json.NewDecoder(req.Body).Decode(&request); e != nil {
		f.t.Fatal(e)
	}
	m, p := request.Method, request.Params
	f.counts[m]++
	resp := func(code int, s string) (*http.Response, error) {
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(s)), Header: http.Header{"Retry-After": {"37"}}}, nil
	}
	if f.override != nil {
		if code, raw, match := f.override(m, p); match {
			return resp(code, raw)
		}
	}
	var result any
	switch m {
	case "eth_chainId":
		result = "0x1"
	case "eth_getBlockByNumber":
		if string(p[1]) != "false" {
			f.t.Fatalf("token scanner requested a full block: %s", p)
		}
		var block string
		json.Unmarshal(p[0], &block)
		n := 3
		switch block {
		case "latest":
			n = 8
		case "finalized":
			n = 3
		default:
			num, ok := quantity(block)
			if !ok {
				f.t.Fatal("invalid tag", block)
			}
			n = int(num)
		}
		h := f.header(n)
		result = map[string]string{"number": tag(h.Height), "hash": h.Hash, "timestamp": tag(h.Time)}
	case "eth_getLogs":
		var q struct {
			Address            []string
			Topics             []json.RawMessage
			FromBlock, ToBlock string
		}
		if e := json.Unmarshal(p[0], &q); e != nil {
			f.t.Fatal(e)
		}
		filter, _ := makeFilter(f.scopes)
		if !reflect.DeepEqual(q.Address, keys(filter.contracts, false)) || len(q.Topics) != 3 || string(q.Topics[0]) != fmt.Sprintf("%q", Transfer) || string(q.Topics[1]) != "null" {
			f.t.Fatal("unsafe/incorrect filter", q)
		}
		var recipients []string
		if e := json.Unmarshal(q.Topics[2], &recipients); e != nil || !reflect.DeepEqual(recipients, keys(filter.recipients, true)) {
			f.t.Fatal("unscoped recipient")
		}
		lo, ok := quantity(q.FromBlock)
		hi, ok2 := quantity(q.ToBlock)
		if !ok || !ok2 || lo != 1 || hi != 3 {
			f.t.Fatal("wrong range", q)
		}
		result = f.logs
	case "eth_getTransactionReceipt":
		if string(p[0]) != fmt.Sprintf("%q", hash(99)) {
			f.t.Fatal("wrong tx hash")
		}
		result = f.rc
	case "eth_call":
		var q map[string]string
		json.Unmarshal(p[0], &q)
		if !token(q["to"]) || q["data"] != "0x313ce567" || string(p[1]) != "\"0x3\"" {
			f.t.Fatal("incorrect decimals call")
		}
		result = hash(6)
	default:
		f.t.Fatal("unplanned method", m)
	}
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "result": result})
	if err != nil {
		f.t.Fatal(err)
	}
	return resp(200, string(raw))
}
func (f *fixture) scan() ([]Event, error) {
	return f.client.Scan(context.Background(), f.header(3), 1, 3, f.scopes)
}
func TestSharedScan(t *testing.T) {
	f := initial(t)
	heads, e := f.client.Heads(t.Context())
	if e != nil || heads.Finalized != f.header(3) || heads.Latest != f.header(8) {
		t.Fatal(heads, e)
	}
	got, e := f.scan()
	if e != nil {
		t.Fatal(e)
	}
	if len(got) != 2 || got[0] != (Event{hash(99), hash(2), USDT, sender, a, "110000", 2, f.header(2).Time, 6, 9, 1}) || got[1] != (Event{hash(99), hash(2), USDC, sender, b, "110000", 2, f.header(2).Time, 6, 10, 2}) {
		t.Fatal(got)
	}
	if f.counts["eth_chainId"] != 1 || f.counts["eth_getBlockByNumber"] != 4 || f.counts["eth_getLogs"] != 1 || f.counts["eth_getTransactionReceipt"] != 1 {
		t.Fatal(f.counts)
	}
}
func TestEmptyAndNonpayable(t *testing.T) {
	f := initial(t)
	f.scopes = []Scope{{USDT, a}}
	f.logs = []wireLog{}
	got, e := f.scan()
	if e != nil || len(got) != 0 || f.counts["eth_getTransactionReceipt"] != 0 {
		t.Fatal(got, e)
	}
	for _, modify := range []func(*wireLog){
		func(l *wireLog) { l.Topics[1] = hash(0) }, func(l *wireLog) { l.Topics[1] = l.Topics[2] }, func(l *wireLog) { l.Data = hash(0) },
	} {
		f := initial(t)
		l := f.logs[2]
		modify(&l)
		f.logs = []wireLog{l}
		got, e := f.scan()
		if e != nil || len(got) != 0 || f.counts["eth_getTransactionReceipt"] != 0 {
			t.Fatal(got, e)
		}
	}
}
func TestInconsistentEvidenceIsNotEmpty(t *testing.T) {
	for name, modify := range map[string]func(*fixture){
		"receipt_status":              func(f *fixture) { f.rc.Status = "0x0" },
		"receipt_hash":                func(f *fixture) { f.rc.TransactionHash = hash(121) },
		"receipt_block":               func(f *fixture) { f.rc.BlockHash = hash(22) },
		"receipt_height":              func(f *fixture) { f.rc.BlockNumber = "0x1" },
		"receipt_position":            func(f *fixture) { f.rc.TransactionIndex = "0x8" },
		"receipt_log_changed":         func(f *fixture) { f.rc.Logs[1].Data = hash(12) },
		"removed":                     func(f *fixture) { f.logs[1].Removed = json.RawMessage("true") },
		"null_removed":                func(f *fixture) { f.logs[1].Removed = json.RawMessage("null") },
		"receipt_removed":             func(f *fixture) { f.rc.Logs[0].Removed = json.RawMessage("true") },
		"reordered_receipt":           func(f *fixture) { f.rc.Logs[1], f.rc.Logs[0] = f.rc.Logs[0], f.rc.Logs[1] },
		"missing_sibling_from_result": func(f *fixture) { f.logs = f.logs[2:] },
		"missing_last_receipt_log":    func(f *fixture) { f.rc.Logs = f.rc.Logs[:2] },
		"conflicting_duplicate":       func(f *fixture) { f.logs[3].Data = hash(11) },
		"malformed_raw":               func(f *fixture) { f.logs[1].Data = "0x1" },
		"unpadded_topic": func(f *fixture) {
			f.logs[1].Topics = append([]string(nil), f.logs[1].Topics...)
			f.logs[1].Topics[2] = "0xff" + f.logs[1].Topics[2][4:]
		},
		"wrong_topic":               func(f *fixture) { f.logs[1].Topics = []string{hash(15), word(sender), word(a)} },
		"wrong_contract":            func(f *fixture) { f.logs[1].Address = sender },
		"wrong_recipient":           func(f *fixture) { f.logs[1].Topics = []string{Transfer, word(a), word(sender)} },
		"offrange":                  func(f *fixture) { f.logs[1].BlockNumber = "0x4" },
		"canonical_block_disagrees": func(f *fixture) { f.logs[1].BlockHash = hash(7); f.rc.BlockHash = hash(7) },
	} {
		t.Run(name, func(t *testing.T) {
			f := initial(t)
			modify(f)
			got, e := f.scan()
			if !errors.Is(e, ErrEvidence) || got != nil {
				t.Fatal(got, e)
			}
		})
	}
}
func TestWireLimitsAndFailure(t *testing.T) {
	const prefix = "{\"jsonrpc\":\"2.0\",\"id\":1,"
	for _, tc := range []struct {
		name string
		code int
		wire string
		want error
	}{
		{"exact_alchemy_400", 400, prefix + "\"error\":{\"code\":-32600,\"message\":\"You can make eth_getLogs requests with up to a 100 block range. Based on your parameters, this block range should work:\"}}", ErrRangeLimit},
		{"arbitrary400", 400, prefix + "\"error\":{\"code\":-32600,\"message\":\"unable to read block range\"}}", ErrUnavailable},
		{"429", 429, "no quota", ErrRateLimit}, {"503", 503, "retry later", ErrRateLimit}, {"range413", 413, "too large", ErrRangeLimit}, {"forbidden", 403, "forbidden", ErrUnavailable},
		{"null", 200, prefix + "\"result\":null}", ErrEvidence}, {"missing", 200, prefix + "\"wrong\":[]}", ErrEvidence}, {"wrong_type", 200, prefix + "\"result\":{}}", ErrEvidence},
		{"wrong_id", 200, "{\"id\":2,\"jsonrpc\":\"2.0\",\"result\":[]}", ErrEvidence}, {"oversize_logs", 200, strings.Repeat("x", maxBody+1), ErrRangeLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := initial(t)
			f.override = func(m string, _ []json.RawMessage) (int, string, bool) { return tc.code, tc.wire, m == "eth_getLogs" }
			got, e := f.scan()
			if got != nil || !errors.Is(e, tc.want) {
				t.Fatal(got, e)
			}
			if tc.want == ErrRateLimit && RetryAfter(e) != 37*time.Second {
				t.Fatal(RetryAfter(e))
			}
		})
	}
	f := initial(t)
	f.client.cap = len(f.logs)
	got, e := f.scan()
	if got != nil || !errors.Is(e, ErrRangeLimit) {
		t.Fatal(got, e)
	}
}
func TestPinAndDecimals(t *testing.T) {
	f := initial(t)
	if e := f.client.VerifyToken(t.Context(), USDT); e != nil {
		t.Fatal(e)
	}
	if e := f.client.VerifyToken(t.Context(), USDC); e != nil {
		t.Fatal(e)
	}
	if e := f.client.VerifyToken(t.Context(), sender); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	f.base -= 3600
	if e := f.client.VerifyToken(t.Context(), USDT); !errors.Is(e, ErrEvidence) {
		t.Fatal("stale setup", e)
	}
	f = initial(t)
	f.override = func(m string, _ []json.RawMessage) (int, string, bool) {
		return 200, `{"id":1,"jsonrpc":"2.0","result":"0x38"}`, m == "eth_chainId"
	}
	if _, e := f.client.Heads(t.Context()); !errors.Is(e, ErrEvidence) {
		t.Fatal(e)
	}
	if got, e := f.scan(); got != nil || !errors.Is(e, ErrEvidence) {
		t.Fatal(got, e)
	}
	f = initial(t)
	if got, e := f.client.Scan(t.Context(), f.header(8), 1, 3, f.scopes); got != nil || !errors.Is(e, ErrEvidence) {
		t.Fatal("latest is not finalized", got, e)
	}
	f = initial(t)
	f.override = func(m string, _ []json.RawMessage) (int, string, bool) {
		return 200, `{"id":1,"jsonrpc":"2.0","result":"0x12"}`, m == "eth_call"
	}
	if e := f.client.VerifyToken(t.Context(), USDT); !errors.Is(e, ErrEvidence) {
		t.Fatal("wrong decimals", e)
	}
	f = initial(t)
	f.override = func(m string, p []json.RawMessage) (int, string, bool) {
		return 200, `{"id":1,"jsonrpc":"2.0","result":null}`, m == "eth_getBlockByNumber" && string(p[0]) == "\"0x3\""
	}
	if _, e := f.client.Heads(t.Context()); !errors.Is(e, ErrEvidence) {
		t.Fatal("unconfirmed numeric pin", e)
	}
}
func TestBoundInputs(t *testing.T) {
	for _, s := range []string{"http://mainnet.invalid", "https://user:pass@example.com/x", "https://example.com/x#frag", "http://127.example.com/"} {
		if _, e := New(s); !errors.Is(e, ErrInvalid) {
			t.Fatal(s, e)
		}
	}
	f := initial(t)
	for _, ss := range [][]Scope{nil, {{sender, a}}, {{USDT, "0x" + strings.Repeat("0", 40)}}, make([]Scope, MaxScopes+1)} {
		if _, e := f.client.Scan(t.Context(), f.header(3), 1, 3, ss); !errors.Is(e, ErrInvalid) {
			t.Fatal(e)
		}
	}
	if _, e := f.client.Scan(t.Context(), f.header(2000), 0, MaxSpan, f.scopes); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	if len(f.counts) != 0 {
		t.Fatal(f.counts)
	}
}

func TestAmbiguousEvidenceNeverReturnsEvents(t *testing.T) {
	for _, tc := range []struct {
		name, method string
		mutate       func(string) string
	}{
		{"two_results", "eth_getLogs", func(string) string { return `{"id":1,"jsonrpc":"2.0","result":null,"Result":[]}` }},
		{"escaped_result_key", "eth_getLogs", func(string) string { return `{"id":1,"jsonrpc":"2.0","result":null,"r\u0065sult":[]}` }},
		{"receipt_case_alias", "eth_getTransactionReceipt", func(raw string) string { return strings.Replace(raw, `"Status":`, `"status":"0x0","Status":`, 1) }},
		{"receipt_fold_alias", "eth_getTransactionReceipt", func(raw string) string { return strings.Replace(raw, `"Status":`, `"\u017ftatus":"0x0","Status":`, 1) }},
		{"log_nested_alias", "eth_getTransactionReceipt", func(raw string) string { return strings.Replace(raw, `"LogIndex":`, `"logIndex":"0x1","LogIndex":`, 1) }},
		{"excess_nesting", "eth_getTransactionReceipt", func(raw string) string {
			return strings.Replace(raw, `"Status":`, `"extension":`+strings.Repeat("[", 34)+"0"+strings.Repeat("]", 34)+`,"Status":`, 1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := initial(t)
			base, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "result": f.rc})
			if err != nil {
				t.Fatal(err)
			}
			changed := tc.mutate(string(base))
			if changed == string(base) {
				t.Fatal("fixture did not mutate")
			}
			f.override = func(m string, _ []json.RawMessage) (int, string, bool) { return 200, changed, m == tc.method }
			got, e := f.scan()
			if got != nil || !errors.Is(e, ErrEvidence) {
				t.Fatal(got, e)
			}
		})
	}
}
