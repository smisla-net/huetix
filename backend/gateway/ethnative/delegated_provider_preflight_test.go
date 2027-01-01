package ethnative

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math/big"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

const providerPreflightEnv = "HUETIX_TEST_DELEGATED_PROVIDER_PREFLIGHT_FILE"

type delegatedProviderPreflight struct {
	DiscoveryURL  string                `json:"discovery_url"`
	TraceURL      string                `json:"trace_url"`
	Positive      DelegatedProofControl `json:"positive"`
	Reduced       DelegatedProofControl `json:"reduced"`
	ReducedNetWei string                `json:"reduced_net_wei"`
}

func readProviderPreflight(path string) (delegatedProviderPreflight, error) {
	var v delegatedProviderPreflight
	refused := errors.New("preflight manifest must be a private regular file with two valid independent HTTPS controls")
	private := func(st os.FileInfo) bool {
		return st.Mode().IsRegular() && st.Mode().Perm()&0077 == 0 && st.Size() <= 8192
	}
	if st, err := os.Stat(path); err != nil || !private(st) {
		return v, refused
	}
	f, err := os.Open(path)
	if err != nil {
		return v, refused
	}
	defer f.Close()
	if st, e := f.Stat(); e != nil || !private(st) {
		return v, refused
	}
	raw, err := io.ReadAll(io.LimitReader(f, 8193))
	if err != nil || len(raw) > 8192 || !uniqueRPC(raw) {
		return v, refused
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&v) != nil || dec.Decode(new(any)) != io.EOF {
		return v, refused
	}
	a, errA := url.Parse(v.DiscoveryURL)
	b, errB := url.Parse(v.TraceURL)
	if errA != nil || errB != nil || a == nil || b == nil || a.Scheme != "https" || b.Scheme != "https" ||
		normalizedProviderHost(a) == "" || normalizedProviderHost(b) == "" || normalizedProviderHost(a) == normalizedProviderHost(b) ||
		a.User != nil || b.User != nil || a.Fragment != "" || b.Fragment != "" || !validProviderControls(v) {
		return delegatedProviderPreflight{}, refused
	}
	return v, nil
}

func normalizedProviderHost(u *url.URL) string {
	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}

func canonicalPreflightAmount(s string) *big.Int {
	if len(s) == 0 || len(s) > 78 {
		return nil
	}
	n, ok := new(big.Int).SetString(s, 10)
	if !ok || n.Sign() <= 0 || n.BitLen() > 256 || n.String() != s {
		return nil
	}
	return n
}

func validProviderControls(v delegatedProviderPreflight) bool {
	for _, c := range []DelegatedProofControl{v.Positive, v.Reduced} {
		a, aOK := ordinaryAddress(c.Recipient)
		tx, txOK := hash(c.TxID)
		h, hOK := hash(c.Anchor.Hash)
		if !aOK || a != c.Recipient || !txOK || tx != c.TxID || !hOK || h != c.Anchor.Hash ||
			c.Anchor.Height <= 0 || c.Anchor.Height == 1<<63-1 || c.Anchor.Time <= 0 ||
			!delegationCode(c.PinnedCode) || canonicalPreflightAmount(c.RawWei) == nil {
			return false
		}
	}
	gross, net := canonicalPreflightAmount(v.Reduced.RawWei), canonicalPreflightAmount(v.ReducedNetWei)
	return v.Positive.TxID != v.Reduced.TxID && net != nil && net.Cmp(gross) < 0
}

func runDelegatedProviderPreflight(ctx context.Context, discovery, trace *Client, v delegatedProviderPreflight) error {
	if !validProviderControls(v) || discovery == nil || trace == nil || discovery == trace {
		return errors.New("invalid delegated controls")
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if QualifyDelegatedSource(ctx, discovery, trace, v.Positive) != nil {
		return errors.New("positive canonical delegated control not proven")
	}
	h, e := discovery.Heads(ctx)
	if e != nil || h.Finalized.Time < time.Now().Unix()-1800 || h.Finalized.Time > time.Now().Unix()+5 {
		return errors.New("reduced control finalized boundary unavailable")
	}
	c := v.Reduced
	observed, e := discovery.DiscoverDelegated(ctx, h.Finalized, c.Anchor, c.Anchor.Height+1, []string{c.Recipient})
	if e != nil {
		return errors.New("reduced canonical control discovery unavailable")
	}
	for _, candidate := range observed.Candidates {
		if candidate.TxHash != c.TxID {
			continue
		}
		if candidate.To != c.Recipient || candidate.Raw != c.RawWei {
			return errors.New("reduced canonical control does not match pinned gross amount")
		}
		proof, e := trace.delegatedStateDiff(ctx, h.Finalized, candidate)
		if e != nil {
			return errors.New("reduced control trace not proven")
		}
		accepted, e := VerifyDelegatedNetCredit(proof.raw, c.Recipient, c.PinnedCode, c.RawWei)
		if e != nil || accepted {
			return errors.New("reduced control did not conclusively fail the exact payment check")
		}
		reduced, e := VerifyDelegatedNetCredit(proof.raw, c.Recipient, c.PinnedCode, v.ReducedNetWei)
		if e != nil || !reduced {
			return errors.New("reduced control did not prove its pinned smaller net delta")
		}
		return nil
	}
	return errors.New("reduced canonical control transaction missing")
}

func TestDelegatedProviderReadOnlyPreflight(t *testing.T) {
	// Never pick a public demo, search for a transaction, inspect the
	// deployment environment, create orders, or send a transfer.
	path := os.Getenv(providerPreflightEnv)
	if path == "" {
		t.Skip("explicit provider controls not supplied")
	}
	controls, err := readProviderPreflight(path)
	if err != nil {
		t.Fatal(err)
	}
	blocks, err := New(controls.DiscoveryURL)
	if err != nil {
		t.Fatal("discovery source rejected")
	}
	defer blocks.Close()
	trace, err := New(controls.TraceURL)
	if err != nil {
		t.Fatal("trace source rejected")
	}
	defer trace.Close()
	if err = runDelegatedProviderPreflight(t.Context(), blocks, trace, controls); err != nil {
		t.Fatal(err)
	}
	t.Log("positive exact credit and distinct partial-forwarding control confirmed read-only")
}

func TestDelegatedProviderPreflightRejectsAmbiguousReducedControl(t *testing.T) {
	for _, mode := range []string{"both proven", "gross duplicated", "missing net field", "wrong expected net", "reduced receipt disagrees", "same canonical transaction"} {
		t.Run(mode, func(t *testing.T) {
			blocks, tracer := newFixture(t, 1), newFixture(t, 1)
			now := time.Now().Unix()
			h2 := ethsource.Header{Height: 2, Hash: word(2), Time: now - 20}
			h3 := ethsource.Header{Height: 3, Hash: word(3), Time: now - 10}
			h4 := ethsource.Header{Height: 4, Hash: word(4), Time: now}
			canon := currentDelegatedHeads{map[int64]ethsource.Header{2: h2, 3: h3, 4: h4}, ethsource.Heads{Latest: h4, Finalized: h4}}
			blocks.c.source, tracer.c.source = canon, canon
			tracer.c.pin.Store(nil)
			x, y := blocks.add(3, walletA, 2), blocks.add(3, walletA, 2)
			blocks.block[3]["timestamp"] = numeric(h3.Time)
			// Two sequential sends to the same receiver. Give the second enough
			// gas to forward value and account for both receipts in the block.
			const exactGas, reducedGas = 22_000, 36_000
			blocks.block[3]["gasUsed"] = numeric(exactGas + reducedGas)
			blocks.rc[x]["gasUsed"] = numeric(exactGas)
			blocks.rc[y]["gasUsed"] = numeric(reducedGas)
			for i, id := range []string{x, y} {
				blocks.mutateTx(3, i, func(tx map[string]any) { tx["value"] = numeric(1500); tx["gas"] = numeric(60_000) })
				tracer.rc[id] = maps.Clone(blocks.rc[id])
			}
			if mode == "reduced receipt disagrees" {
				tracer.rc[y]["blockHash"] = word(9)
			}
			var traced []string
			code := "0xef0100" + strings.Repeat("b", 40)
			tracer.override = func(m string, p []json.RawMessage, id int) (string, bool) {
				switch m {
				case "eth_getBlockByNumber":
					return string(wire(id, map[string]any{"number": "0x3", "timestamp": numeric(h3.Time), "hash": h3.Hash, "miner": "0x" + strings.Repeat("e", 40)})), true
				case "debug_traceTransaction":
					var tx string
					if len(p) != 2 || json.Unmarshal(p[0], &tx) != nil || tx != x && tx != y {
						t.Fatal("unexpected trace target")
					}
					traced = append(traced, tx)
					// X retains all 1500; Y starts at X's post-balance and keeps
					// 450 of the same gross. These are synthetic receiver diffs.
					const afterX = 500 + 1500
					before, after := int64(500), int64(afterX)
					if tx == y {
						before, after = afterX, afterX+450
						if mode == "gross duplicated" {
							after = before + 1500
						}
					}
					post := map[string]any{walletA: map[string]any{"balance": numeric(after)}}
					if tx == y && mode == "missing net field" {
						delete(post, walletA)
					}
					return string(wire(id, map[string]any{
						"pre":  map[string]any{walletA: map[string]any{"code": code, "balance": numeric(before)}},
						"post": post,
					})), true
				}
				return "", false
			}
			control := func(id string) DelegatedProofControl {
				return DelegatedProofControl{Anchor: h2, TxID: id, Recipient: walletA, PinnedCode: code, RawWei: "1500"}
			}
			v := delegatedProviderPreflight{Positive: control(x), Reduced: control(y), ReducedNetWei: "450"}
			if mode == "wrong expected net" {
				v.ReducedNetWei = "449"
			}
			if mode == "same canonical transaction" {
				v.Reduced.TxID = x
			}
			e := runDelegatedProviderPreflight(t.Context(), blocks.c, tracer.c, v)
			if (e == nil) != (mode == "both proven") {
				t.Fatalf("two-control result=%v", e)
			}
			// A negative case must reach its own boundary, not fail earlier
			// on an unrelated positive control or a missing second receipt.
			wantTraces := []string{x, y}
			wantReceipts := map[string]int{x: 1, y: 1}
			switch mode {
			case "same canonical transaction":
				wantTraces, wantReceipts = nil, nil
				if len(blocks.full) != 0 {
					t.Fatal("duplicate controls reached discovery")
				}
			case "reduced receipt disagrees":
				wantTraces = []string{x}
			}
			if len(blocks.receipts) != 0 || !maps.Equal(tracer.receipts, wantReceipts) || !slices.Equal(traced, wantTraces) {
				t.Fatal("unexpected delegated discovery, receipt or trace sequence")
			}
		})
	}
}
