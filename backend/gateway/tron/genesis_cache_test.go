package tron

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestWorkspaceScannerGenesisCache(t *testing.T) {
	epoch := time.UnixMilli(ms)
	now := epoch
	genesisID := genesis
	gens, heads, pages, receipts := 0, 0, 0, 0
	transport := pacingRoundTrip(func(r *http.Request) (*http.Response, error) {
		var body obj
		switch r.URL.Path {
		case "/walletsolidity/getblock":
			var query struct {
				ID     string `json:"id_or_num"`
				Detail *bool  `json:"detail"`
			}
			if err := json.NewDecoder(r.Body).Decode(&query); err != nil || query.Detail == nil || *query.Detail {
				t.Errorf("expected a header-only getblock, got %+v, %v", query, err)
			}
			if query.ID == "0" {
				gens++
				body = hdr(0, 0, genesisID)
			} else {
				heads++
				body = hdr(42, now.UnixMilli(), blockID)
			}
		case "/walletsolidity/gettransactionbyid":
			receipts++
			body = obj{}
		default:
			if !strings.HasPrefix(r.URL.Path, "/v1/accounts/") {
				t.Errorf("unexpected path %s", r.URL.Path)
			}
			pages++
			body = obj{"success": true, "data": []any{}, "meta": obj{"at": 1, "page_size": 0}}
		}
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(data)))}, nil
	})
	newFixture := func(constructor func(string) (*Client, error)) *Client {
		c, err := constructor("fixture-key")
		if err != nil {
			t.Fatal(err)
		}
		c.http.Transport = transport
		c.pacer = newRequestPacer(0)
		c.now = func() time.Time { return now }
		return c
	}
	head := Header{Number: 42, TimeMS: ms, ID: blockID}
	c := newFixture(NewWorkspaceClient)
	headOK := func(c *Client) {
		t.Helper()
		if _, err := c.Head(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	pageOK := func() {
		t.Helper()
		if _, err := c.HistoryPage(t.Context(), USDT, receiveHex, ms-1000, ms, ""); err != nil {
			t.Fatal(err)
		}
	}

	headOK(c)
	now = epoch.Add(10*time.Minute - time.Nanosecond)
	pageOK()
	headOK(c)
	if gens != 1 || heads != 2 || pages != 1 {
		t.Fatalf("expected only genesis cached, got genesis/head/pages %d/%d/%d", gens, heads, pages)
	}
	now = epoch.Add(10 * time.Minute)
	pageOK()
	if gens != 2 {
		t.Fatal("workspace cache reused at expiration")
	}

	// A fresh receipt path keeps its old bound and detects a wrong source even
	// while scanning would have used a ten-minute-old proof on this instance.
	now = now.Add(30 * time.Second)
	genesisID = strings.Repeat("e", 64)
	if _, err := c.Resolve(t.Context(), USDT, receiveHex, txid, head); !errors.Is(err, ErrConflict) || gens != 3 || receipts != 0 {
		t.Fatalf("resolve did not reject expired genesis before receipt reads: %v, %d/%d", err, gens, receipts)
	}
	if _, err := c.Head(t.Context()); !errors.Is(err, ErrConflict) || gens != 4 || heads != 2 {
		t.Fatalf("head reused proof after a newer genesis failure: %v, %d/%d", err, gens, heads)
	}
	if _, err := c.HistoryPage(t.Context(), USDT, receiveHex, ms-1000, ms, ""); !errors.Is(err, ErrConflict) || gens != 5 || pages != 2 {
		t.Fatalf("history used invalid genesis: %v, %d/%d", err, gens, pages)
	}
	genesisID = genesis
	headOK(c)
	if _, err := c.Resolve(t.Context(), USDT, receiveHex, txid, head); !errors.Is(err, ErrPending) || gens != 6 || receipts != 1 {
		t.Fatalf("successful recheck did not recover normal receipt behavior: %v, %d/%d", err, gens, receipts)
	}

	headOK(newFixture(NewWorkspaceClient))
	if gens != 7 {
		t.Fatal("fresh workspace client inherited genesis evidence")
	}
	direct := newFixture(NewClient)
	headOK(direct)
	now = now.Add(30 * time.Second)
	headOK(direct)
	if gens != 9 {
		t.Fatal("direct client inherited workspace freshness bound")
	}
}
