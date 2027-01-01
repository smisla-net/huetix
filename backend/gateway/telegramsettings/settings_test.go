package telegramsettings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

const a = "prj_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const b = "prj_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

var now = time.Date(2026, 1, 1, 1, 1, 1, 0, time.UTC)
var global = Bot{Global, 1234, 1}

func base(t *testing.T, p string) Snapshot {
	t.Helper()
	s, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	s, err = s.Replace(0, global, []Destination{
		{ID: "paid", ChatID: -10012345, ThreadID: 2, Locale: "ru", PaymentConfirmed: true},
		{ID: "new", ChatID: -10012345, ThreadID: 1, Locale: "en", InvoiceCreated: true},
		{ID: "ops", ChatID: 12345, Locale: "zh-CN", InvoiceCreated: true, PaymentConfirmed: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func enable(t *testing.T, s Snapshot, id string) Snapshot {
	t.Helper()
	ch, code, e := s.BeginTest(s.Revision, id, "owner-1", now)
	if e != nil {
		t.Fatal(e)
	}
	ch, e = s.Accepted(ch, ch.ChatID, ch.ThreadID, 42, now)
	if e != nil {
		t.Fatal(e)
	}
	n, e := s.Confirm(s.Revision, ch, "owner-1", code.ForSyntheticMessage(), now)
	if e != nil {
		t.Fatal(e)
	}
	return n
}
func specs(s Snapshot) []Destination {
	var ds []Destination
	for _, r := range s.Routes {
		ds = append(ds, r.Destination)
	}
	return ds
}

func TestProjectionAndRevocation(t *testing.T) {
	s := base(t, a)
	binds, e := s.ActiveBindings()
	if e != nil || len(binds) != 0 {
		t.Fatal("not default-off", e)
	}
	s = enable(t, s, "new")
	s = enable(t, s, "paid")
	s = enable(t, s, "ops")
	binds, e = s.ActiveBindings()
	if e != nil || len(binds) != 4 {
		t.Fatal("wanted 4 scoped bindings", binds, e)
	}
	if _, _, e = s.Resolve(b, InvoiceCreated, "new", s.Revision); !errors.Is(e, ErrConflict) {
		t.Fatal("foreign project", e)
	}
	if _, _, e = s.Resolve(a, "webhook.attempt_failed", "new", s.Routes[0].Revision); !errors.Is(e, ErrUnverified) {
		t.Fatal("admin event", e)
	}
	for _, row := range binds {
		r, bot, e := s.Resolve(row.ProjectID, row.EventKind, row.DestinationID, row.Revision)
		if e != nil || bot != global || r.ID != row.DestinationID || row.Slot < 1 || row.Slot > MaxRoutes {
			t.Fatal(row, r, e)
		}
	}
	ds := specs(s)
	for i := range ds {
		if ds[i].ID == "ops" {
			ds[i].PaymentConfirmed = false
		}
	}
	next, e := s.Replace(s.Revision, s.Bot, ds)
	if e != nil {
		t.Fatal(e)
	}
	if _, _, e = next.Resolve(a, PaymentConfirmed, "ops", next.Revision); !errors.Is(e, ErrUnverified) {
		t.Fatal("mute", e)
	}
	if _, _, e = next.Resolve(a, InvoiceCreated, "ops", s.Revision); !errors.Is(e, ErrConflict) {
		t.Fatal("stale intent", e)
	}
	if _, _, e = next.Resolve(a, InvoiceCreated, "ops", next.Revision); e != nil {
		t.Fatal(e)
	}
	old := next
	next, e = next.Disable(next.Revision, "ops")
	if e != nil {
		t.Fatal(e)
	}
	if _, _, e = next.Resolve(a, InvoiceCreated, "ops", next.Revision); !errors.Is(e, ErrUnverified) {
		t.Fatal("disable", e)
	}
	if _, _, e = old.Resolve(a, InvoiceCreated, "ops", old.Revision); e != nil {
		t.Fatal("prior state mutated", e)
	}
}
func TestChangingScopeDisables(t *testing.T) {
	s := enable(t, base(t, a), "new")
	d := specs(s)
	for i := range d {
		if d[i].ID == "new" {
			d[i].ChatID++
		}
	}
	n, e := s.Replace(s.Revision, s.Bot, d)
	if e != nil {
		t.Fatal(e)
	}
	if rows, _ := n.ActiveBindings(); len(rows) != 0 {
		t.Fatal("change chat without test")
	}
	for _, bot := range []Bot{{Project, 1234, 1}, {Global, 1234, 2}, {Global, 5678, 2}} {
		n, e = s.Replace(s.Revision, bot, specs(s))
		if e != nil {
			t.Fatal(e)
		}
		if rows, _ := n.ActiveBindings(); len(rows) != 0 {
			t.Fatal("change bot without test")
		}
	}
	if _, e = s.Replace(s.Revision, Bot{Global, 5678, 1}, specs(s)); !errors.Is(e, ErrInvalid) {
		t.Fatal("reused generation", e)
	}
}
func TestParsingAndBounds(t *testing.T) {
	if _, e := New("other"); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	for _, k := range [][2]string{{"0", ""}, {"1", "0"}, {"+2", ""}, {"01", ""}, {"1", "-1"}, {"1", "0001"}, {" 2", ""}, {"@name", ""}, {fmt.Sprint(int64(1) << 52), ""}, {"9223372036854775807", ""}, {"-1", "2147483648"}} {
		if _, _, e := ParseIDs(k[0], k[1]); !errors.Is(e, ErrInvalid) {
			t.Fatal(k, e)
		}
	}
	if c, tpc, e := ParseIDs("-10012345", ""); e != nil || c != -10012345 || tpc != 0 {
		t.Fatal(c, tpc, e)
	}
	if c, tpc, e := ParseIDs("42", "3"); e != nil || c != 42 || tpc != 3 {
		t.Fatal(c, tpc, e)
	}
	s := base(t, a)
	ds := specs(s)
	for _, k := range []Destination{{ID: "new", ChatID: 56, Locale: "en"}, {ID: "bad title", ChatID: 54, Locale: "en"}, {ID: "id", Locale: "en"}, {ID: "id", ChatID: 12345, Locale: "en"}, {ID: "id", ChatID: 1, Locale: "fr"}, {ID: "id", ChatID: 1, Locale: "en", ThreadID: -1}} {
		if _, e := s.Replace(s.Revision, s.Bot, append(ds, k)); !errors.Is(e, ErrInvalid) {
			t.Fatal(k, e)
		}
	}
	if _, e := s.Replace(0, s.Bot, ds); !errors.Is(e, ErrConflict) {
		t.Fatal("stale edit", e)
	}
	if _, e := s.Replace(s.Revision, s.Bot, make([]Destination, MaxRoutes+1)); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	s.Revision = math.MaxInt64
	if _, e := s.Disable(math.MaxInt64, "ops"); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
}

func TestVerificationFailuresAndReplay(t *testing.T) {
	s := base(t, a)
	c, code, e := s.BeginTest(s.Revision, "new", "owner", now)
	if e != nil {
		t.Fatal(e)
	}
	txt := code.ForSyntheticMessage()
	if len(txt) != 32 {
		t.Fatal("noncanonical code")
	}
	encoded, _ := json.Marshal(code)
	if strings.Contains(fmt.Sprintf("%v %#v %s", code, code, encoded), txt) {
		t.Fatal("code in diagnostics")
	}
	if _, e = s.Confirm(s.Revision, c, "owner", txt, now); !errors.Is(e, ErrUnverified) {
		t.Fatal("unaccepted test")
	}
	if _, e = s.Accepted(c, c.ChatID, 0, 11, now); !errors.Is(e, ErrUnverified) {
		t.Fatal("wrong topic")
	}
	if _, e = s.Accepted(c, c.ChatID+1, c.ThreadID, 11, now); !errors.Is(e, ErrUnverified) {
		t.Fatal("wrong chat")
	}
	if _, e = s.Accepted(c, c.ChatID, c.ThreadID, 0, now); !errors.Is(e, ErrUnverified) {
		t.Fatal("no message id")
	}
	c, e = s.Accepted(c, c.ChatID, c.ThreadID, 11, now)
	if e != nil {
		t.Fatal(e)
	}
	ch2, _, _ := s.BeginTest(s.Revision, "paid", "owner", now)
	ch2, _ = s.Accepted(ch2, ch2.ChatID, ch2.ThreadID, 12, now)
	cases := []struct {
		s            Snapshot
		c            Challenge
		actor, proof string
		at           time.Time
	}{
		{s, c, "other", txt, now}, {s, c, "owner", strings.Repeat("c", 32), now}, {s, ch2, "owner", txt, now},
		{s, c, "owner", txt, now.Add(ChallengeTTL)}, {s, c, "owner", txt, now.Add(-time.Second)},
		{base(t, b), c, "owner", txt, now},
	}
	for i, x := range cases {
		if _, e = x.s.Confirm(x.s.Revision, x.c, x.actor, x.proof, x.at); !errors.Is(e, ErrUnverified) {
			t.Fatal(i, e)
		}
	}
	n, e := s.Confirm(s.Revision, c, "owner", txt, now.Add(time.Minute))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = n.Confirm(n.Revision, c, "owner", txt, now); !errors.Is(e, ErrUnverified) {
		t.Fatal("replay", e)
	}
	if _, _, e = n.Resolve(a, PaymentConfirmed, "paid", s.Revision); !errors.Is(e, ErrUnverified) {
		t.Fatal("activated sibling topic", e)
	}
}

func TestVaultScope(t *testing.T) {
	if _, e := NewVault([]byte("short")); !errors.Is(e, ErrSecret) {
		t.Fatal(e)
	}
	v, e := NewVault(bytes.Repeat([]byte{7}, 32))
	if e != nil {
		t.Fatal(e)
	}
	tok := []byte("1234:fake_synthetic_token_for_test")
	bot, ciphertext, e := v.Seal(a, 2, tok)
	if e != nil || bot != (Bot{Project, 1234, 2}) {
		t.Fatal(e, bot)
	}
	_, ct2, e := v.Seal(a, 2, tok)
	if e != nil || bytes.Equal(ct2, ciphertext) || bytes.Contains(ciphertext, tok) {
		t.Fatal("nonce or encryption", e)
	}
	cleartext, e := v.Open(a, bot, ciphertext)
	if e != nil || !bytes.Equal(cleartext, tok) {
		t.Fatal("valid open", e)
	}
	clear(cleartext)
	for _, k := range []struct {
		project string
		b       Bot
	}{{b, bot}, {a, Bot{Global, 1234, 2}}, {a, Bot{Project, 1235, 2}}, {a, Bot{Project, 1234, 1}}} {
		if _, e = v.Open(k.project, k.b, ciphertext); !errors.Is(e, ErrSecret) {
			t.Fatal("crossed scope", e)
		}
	}
	v2, _ := NewVault(bytes.Repeat([]byte{1}, 32))
	if _, e = v2.Open(a, bot, ciphertext); !errors.Is(e, ErrSecret) {
		t.Fatal("wrong key", e)
	}
	ciphertext[0] ^= 1
	if _, e = v.Open(a, bot, ciphertext); !errors.Is(e, ErrSecret) {
		t.Fatal("tampered", e)
	}
	for _, bad := range []string{"1234:../path-in-url", "1234:too-short", "01:synthetic_valid_body_here", "1234:synthetic_valid_body_here\n"} {
		if _, _, e = v.Seal(a, 2, []byte(bad)); !errors.Is(e, ErrSecret) {
			t.Fatal("invalid token accepted")
		}
	}
}

func TestIndependentDestinationRevisions(t *testing.T) {
	s := base(t, a)
	// Two tests begun before either route is active, in different topics.
	first, one, _ := s.BeginTest(s.Revision, "new", "owner", now)
	second, two, _ := s.BeginTest(s.Revision, "paid", "owner", now)
	first, _ = s.Accepted(first, first.ChatID, first.ThreadID, 1, now)
	s, e := s.Confirm(s.Revision, first, "owner", one.ForSyntheticMessage(), now)
	if e != nil {
		t.Fatal(e)
	}
	intents, e := s.ActiveBindings()
	if e != nil || len(intents) != 1 {
		t.Fatal(intents, e)
	}
	issued := intents[0]
	// Completing the second challenge with the fresh aggregate CAS works without
	// asking the operator for a new code or losing the first queued notification.
	second, e = s.Accepted(second, second.ChatID, second.ThreadID, 2, now)
	if e != nil {
		t.Fatal(e)
	}
	s, e = s.Confirm(s.Revision, second, "owner", two.ForSyntheticMessage(), now)
	if e != nil {
		t.Fatal(e)
	}
	check := func() {
		t.Helper()
		if _, _, err := s.Resolve(a, issued.EventKind, issued.DestinationID, issued.Revision); err != nil {
			t.Fatal("unrelated mutation cancelled delivery", err)
		}
	}
	check()
	s, e = s.Replace(s.Revision, s.Bot, specs(s))
	if e != nil {
		t.Fatal(e)
	}
	check()
	s, e = s.Disable(s.Revision, "paid")
	if e != nil {
		t.Fatal(e)
	}
	check()
	d := specs(s)
	for i := range d {
		if d[i].ID == "new" {
			d[i].Locale = "zh-CN"
		}
	}
	s, e = s.Replace(s.Revision, s.Bot, d)
	if e != nil {
		t.Fatal(e)
	}
	if _, _, e := s.Resolve(a, issued.EventKind, issued.DestinationID, issued.Revision); !errors.Is(e, ErrConflict) {
		t.Fatal("stale delivery after own edit", e)
	}
	d = specs(s)
	var remaining []Destination
	for _, dest := range d {
		if dest.ID != "new" {
			remaining = append(remaining, dest)
		}
	}
	s, e = s.Replace(s.Revision, s.Bot, remaining)
	if e != nil {
		t.Fatal(e)
	}
	s, e = s.Replace(s.Revision, s.Bot, d)
	if e != nil {
		t.Fatal(e)
	}
	if _, _, e := s.Resolve(a, issued.EventKind, issued.DestinationID, issued.Revision); !errors.Is(e, ErrConflict) {
		t.Fatal("resurrected removed intent", e)
	}
}
