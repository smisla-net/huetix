package tonsource

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"testing"
)

func TestExactSavedConflictNeedsPositiveFinalizedSameLTEvidence(t *testing.T) {
	a := fixtureAddress(t)
	ctx := context.Background()
	wanted := Cursor{LT: headLT - 1, Hash: digest(9)}
	for _, tc := range []struct {
		name                      string
		hasHashRow, hasLTOOnlyRow bool
		alternateLT               uint64
		hash                      byte
		code                      string
		want                      error
		conflict                  bool
		requests                  int
	}{
		{"matching exact", true, false, wanted.LT, 9, "finalized", nil, false, 1},
		{"exact endpoint returned alternate canonical hash", true, false, wanted.LT, 18, "finalized", ErrHistoryConflict, true, 1},
		{"healthy empty then positively different", false, true, wanted.LT, 18, "finalized", ErrHistoryConflict, true, 2},
		{"healthy empty twice without positive proof", false, false, 0, 0, "", ErrHistoryGap, false, 2},
		{"unknown missing hash compatibility", false, true, wanted.LT, 9, "finalized", nil, false, 2},
		{"later address row is not evidence of mismatch", false, true, wanted.LT + 1, 18, "finalized", ErrHistoryConflict, false, 2},
		{"nonfinal never proof", false, true, wanted.LT, 18, "confirmed", ErrUnfinalized, false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := fixture(t, "", 2, func(w http.ResponseWriter, r *http.Request) {
				calls++
				q := r.URL.Query()
				if q.Get("account") != a.Raw() || q.Get("lt") != strconv.FormatUint(wanted.LT, 10) || q.Get("limit") != "1" || calls == 1 && q.Get("hash") != hashString(9) || calls > 1 && q.Has("hash") {
					t.Errorf("unexpected query %d: %v", calls, q)
				}
				rows := []any{}
				if calls == 1 && tc.hasHashRow || calls == 2 && tc.hasLTOOnlyRow {
					row := rowFor(a, tc.alternateLT, tc.hash, 0, 0, false)
					row["finality"] = tc.code
					rows = append(rows, row)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"transactions": rows})
			})
			b := c.bindBoundary(fallbackBound())
			result, e := c.Exact(ctx, a, b, wanted)
			var conflict *SavedCursorConflict
			if !errors.Is(e, tc.want) || errors.As(e, &conflict) != tc.conflict || calls != tc.requests {
				t.Fatal("unproven/incorrect classification", e, conflict, calls)
			}
			if tc.want == nil && result.Cursor != wanted {
				t.Fatal(result.Cursor)
			}
			if tc.conflict {
				if conflict.Expected != wanted || conflict.Actual.LT != wanted.LT || conflict.Actual.Hash != digest(tc.hash) || conflict.Observed.Cursor != conflict.Actual ||
					conflict.ViaPredecessor || !conflict.Observed.finalized || conflict.Observed.Account != a || len(conflict.Observed.Raw) == 0 || !result.Cursor.Empty() {
					t.Fatal("cannot audit positive conflicting row", conflict)
				}
			}
		})
	}
}

func TestPageCanProveConflictOnlyAtPersistedStop(t *testing.T) {
	a := fixtureAddress(t)
	ctx := context.Background()
	expected := Cursor{LT: headLT - 11, Hash: digest(8)}
	head := Cursor{LT: headLT, Hash: digest(10)}
	for _, kind := range []string{"predecessor shows alternate", "row shows alternate", "intermediate mismatch only", "go args are not evidence"} {
		t.Run(kind, func(t *testing.T) {
			calls := 0
			c := fixture(t, "", 2, func(w http.ResponseWriter, r *http.Request) {
				calls++
				first := rowFor(a, headLT, 10, expected.LT, 8, false)
				var rows []any
				switch kind {
				case "predecessor shows alternate":
					first["prev_trans_hash"] = hashString(80)
					rows = []any{first}
				case "row shows alternate":
					rows = []any{first, rowFor(a, expected.LT, 80, 0, 0, false)}
				case "intermediate mismatch only":
					if calls == 1 {
						first["prev_trans_lt"] = strconv.FormatUint(headLT-2, 10)
						first["prev_trans_hash"] = hashString(9)
						rows = []any{first, rowFor(a, expected.LT, 8, 0, 0, false)}
					} else {
						if r.URL.Query().Get("lt") != strconv.FormatUint(headLT-2, 10) || r.URL.Query().Get("hash") != hashString(9) {
							t.Error(r.URL.Query())
						}
						rows = []any{rowFor(a, headLT-2, 99, expected.LT, 8, false)}
					}
				default:
					t.Error("caller-supplied mismatch must not fetch/check as source evidence")
					rows = []any{}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"transactions": rows})
			})
			request := head
			if kind == "go args are not evidence" {
				request = Cursor{LT: expected.LT, Hash: digest(80)}
			}
			b := c.bindBoundary(fallbackBound())
			p, e := c.Page(ctx, a, b, request, expected)
			var conflict *SavedCursorConflict
			strong := kind == "row shows alternate" || kind == "predecessor shows alternate"
			if !errors.Is(e, ErrHistoryConflict) || errors.As(e, &conflict) != strong || p.Reached || len(p.Transactions) != 0 {
				t.Fatal(p, e, conflict)
			}
			if strong {
				via := kind == "predecessor shows alternate"
				if conflict.Expected != expected || conflict.Actual != (Cursor{LT: expected.LT, Hash: digest(80)}) ||
					conflict.ViaPredecessor != via || len(conflict.Observed.Raw) == 0 || !conflict.Observed.finalized {
					t.Fatal(conflict)
				}
				if via && conflict.Observed.Prev != conflict.Actual || !via && conflict.Observed.Cursor != conflict.Actual {
					t.Fatal(conflict)
				}
			}
			if kind == "intermediate mismatch only" && calls != 2 || kind == "go args are not evidence" && calls != 0 {
				t.Fatal(calls)
			}
		})
	}
}
