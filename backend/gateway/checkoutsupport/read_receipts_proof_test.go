package checkoutsupport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"
)

const guestProofFixtureOrigin = "https://checkout.example.org"

func TestGuestReadProofTwoTabsAndRoles(t *testing.T) {
	a, b, mem, s := supportTest(t)
	ctx := t.Context()
	left, right := openSupport(t, s, a), openSupport(t, s, a)
	owner := func(_ context.Context, scope Scope) error {
		if scope != a {
			return ErrAccess
		}
		return nil
	}
	const epoch = 7 // modeled policy epoch; the stock hook supplies the locked value
	snapshot := func(o Opened) (guestReadBinding, guestReadProof) {
		t.Helper()
		if _, err := s.GuestSend(ctx, a, o.ID, o.Key, keyAt(1), "question=<private-text>"); err != nil {
			t.Fatal("question=<private-text>")
		}
		if _, err := s.StaffSend(ctx, a, o.ID, owner, keyAt(2), "reply=<private-text>"); err != nil {
			t.Fatal("reply=<private-text>")
		}
		page, err := s.GuestRead(ctx, a, o.ID, o.Key, 0)
		if err != nil || len(page) != 2 {
			t.Fatal("authenticated guest snapshot")
		}
		binding, err := bindGuestRead(guestProofFixtureOrigin, a, o.ID, o.Key)
		if err != nil {
			t.Fatal("binding")
		}
		p, err := binding.snapshot(epoch, mem.now, o.ExpiresAt, 0, page)
		if err != nil || strings.Contains(p.wire, o.Key.Token()) || strings.Contains(p.wire, o.ID.String()) ||
			strings.Contains(p.wire, a.Project()) || strings.Contains(p.wire, a.Trade()) ||
			strings.Contains(p.wire, "question=<private-text>") || strings.Contains(p.wire, "reply=<private-text>") {
			t.Fatal("unexpected data in proof")
		}
		return binding, p
	}
	l, old := snapshot(left)
	r, current := snapshot(right)
	for _, tc := range []struct {
		key      guestReadBinding
		proof    guestReadProof
		epoch    int64
		incoming Author
		seq      uint64
		allow    bool
	}{
		{r, old, epoch, Support, 2, false}, // old tab, new cookie, same trade and same seq
		{l, current, epoch, Support, 2, false},
		{l, old, epoch + 1, Support, 2, false},
		{l, old, epoch, Buyer, 2, false},
		{l, old, epoch, Support, 1, false},
		{l, old, epoch, Support, 3, false},
		{l, old, epoch, Support, 2, true},
		{r, current, epoch, Support, 2, true},
	} {
		challenge, err := tc.key.challenge([]string{tc.proof.wire})
		if err != nil || (challenge.verify(tc.epoch, mem.now, left.ExpiresAt, tc.incoming, []uint64{tc.seq}) == nil) != tc.allow {
			t.Fatal("stale tab, epoch, role, or sequence mismatch")
		}
	}
	for _, variant := range []struct {
		scope Scope
		id    TicketID
		key   GuestKey
	}{
		{a, left.ID, right.Key}, {a, right.ID, left.Key},
		{Scope{a.project, b.trade}, left.ID, left.Key}, {Scope{b.project, a.trade}, left.ID, left.Key},
	} {
		other, err := bindGuestRead(guestProofFixtureOrigin, variant.scope, variant.id, variant.key)
		if err != nil {
			t.Fatal("fixture scope")
		}
		challenge, err := other.challenge([]string{old.wire})
		if err != nil || challenge.verify(epoch, mem.now, left.ExpiresAt, Support, []uint64{2}) != ErrAccess {
			t.Fatal("every component of the current guest binding is required")
		}
	}
	if _, err := s.GuestRead(ctx, a, left.ID, right.Key, 0); err != ErrAccess {
		t.Fatal("proof cannot substitute for a guest grant")
	}
	// Model the commit callback only. The tagged store case separately
	// checks first-writer timestamp behavior in PostgreSQL.
	seen := make(map[TicketID]time.Time)
	acknowledge := func(o Opened, proof guestReadProof) error {
		binding, err := bindGuestRead(guestProofFixtureOrigin, a, o.ID, o.Key)
		if err != nil {
			return err
		}
		challenge, err := binding.challenge([]string{proof.wire})
		if err != nil {
			return err
		}
		return s.withTicket(ctx, a, o.ID, o.Key, nil, func(ticket *Ticket, at time.Time) error {
			if len(ticket.messages) != 2 || ticket.messages[1].message.Author != Support ||
				challenge.verify(epoch, at, ticket.expires, Support, []uint64{2}) != nil {
				return ErrAccess
			}
			if _, exists := seen[ticket.id]; !exists {
				seen[ticket.id] = at
			}
			return nil
		})
	}
	if acknowledge(right, old) != ErrAccess || len(seen) != 0 || acknowledge(right, current) != nil {
		t.Fatal("stale tab wrote a mark, or correct original rejected")
	}
	first := mem.now
	mem.now = mem.now.Add(time.Second)
	if acknowledge(right, current) != nil || len(seen) != 1 || !seen[right.ID].Equal(first) {
		t.Fatal("replay changed the first observed time")
	}
	mem.now = left.ExpiresAt
	if _, err := s.GuestRead(ctx, a, left.ID, left.Key, 0); err != ErrAccess {
		t.Fatal("expired ticket cannot mint a snapshot")
	}
}

// Synthetic deterministic cross-language vector. Compare a hash, not raw
// proof material in a failure message. The public sender's own rows and
// unreturned pages must not receive acknowledgement tags.
func TestGuestReadProofCanonicalSubset(t *testing.T) {
	a, _, _, _ := supportTest(t)
	id, err := ParseTicketID(keyAt(1))
	if err != nil {
		t.Fatal("ticket")
	}
	var guest GuestKey
	for i := range guest.raw {
		guest.raw[i] = byte(i + 1)
	}
	b, err := bindGuestRead(guestProofFixtureOrigin, a, id, guest)
	if err != nil {
		t.Fatal("binding")
	}
	page := []Message{
		{Sequence: 1, Author: Buyer}, {Sequence: 2, Author: Support},
		{Sequence: 3, Author: Buyer}, {Sequence: 4, Author: Support},
	}
	now := time.UnixMicro(1797281000123456).UTC()
	expires := now.Add(TicketTTL)
	proof, err := b.snapshot(7, now, expires, 0, page)
	if err != nil {
		t.Fatal("guest page")
	}
	var nonce [16]byte
	for i := range nonce {
		nonce[i] = byte(128 + i)
	}
	vector, err := b.encode(7, 1797281090123456, nonce, []uint64{2, 4})
	sum := sha256.Sum256([]byte(vector.wire))
	if err != nil || hex.EncodeToString(sum[:]) != "bdbfb41c7f223fe8ac5fad3a97d3aa7fe8d8bb187cb4a158654ea028e6c8e2c1" {
		t.Fatal("noncanonical proof")
	}
	parts := strings.Split(proof.wire, ".")
	if len(parts) != 8 || parts[0] != "v2" || parts[1] != "1797281090123456" ||
		len(parts[2]) != 22 || parts[4] != "2" || parts[6] != "4" {
		t.Fatal("proof must cover only the visible candidate rows")
	}
	prefix := strings.Join(parts[:4], ".")
	four := prefix + "." + strings.Join(parts[6:], ".")
	accepted := func(headers []string, seqs ...uint64) bool {
		c, e := b.challenge(headers)
		return e == nil && c.verify(7, now, expires, Support, seqs) == nil
	}
	if !accepted([]string{prefix}) || !accepted([]string{four}, 4) || !accepted([]string{proof.wire}, 2, 4) ||
		accepted([]string{four}, 2) || accepted([]string{four}, 2, 4) || accepted([]string{proof.wire}, 4) ||
		accepted([]string{prefix}, 4) || accepted([]string{four}) {
		t.Fatal("only the exact snapshot prefix or the chosen sparse subset is valid")
	}
	tail, err := b.snapshot(7, now, expires, 2, page[2:])
	if err != nil || tail.wire == four || !accepted([]string{tail.wire}, 4) {
		t.Fatal("each response requires an independent nonce")
	}
	for _, values := range [][]string{
		nil, {""}, {"v1"}, {four, four}, {four + "="}, {four + "\n"}, {strings.ToUpper(four)},
		{strings.Replace(four, ".4.", ".04.", 1)}, {strings.Repeat("x", guestProofMaxBytes+1)},
		{prefix + ".4." + parts[5]}, {"v1" + four[2:]}, {four + ", " + four},
		{strings.Replace(four, parts[2], strings.Repeat("A", 22), 1)},
		{strings.Replace(four, parts[2], parts[2][:21]+"B", 1)},
	} {
		if accepted(values, 4) {
			t.Fatal("malformed or duplicated proof")
		}
	}
	for _, invalid := range [][]uint64{{0}, {65}, {4, 4}, {4, 2}, {1, 2, 3, 4}} {
		if accepted([]string{proof.wire}, invalid...) {
			t.Fatal("noncanonical or unsigned sequence set")
		}
	}
	for _, invalid := range [][]Message{
		{{Sequence: 1, Author: "other"}}, {{Sequence: 2, Author: Support}},
		{{Sequence: 1, Author: Support}, {Sequence: 3, Author: Buyer}}, make([]Message, MaxReadMessages+1),
	} {
		if _, err := b.snapshot(7, now, expires, 0, invalid); err != ErrAccess {
			t.Fatal("malformed snapshot")
		}
	}
	if _, err := b.snapshot(0, now, expires, 0, page); err != ErrAccess {
		t.Fatal("missing epoch")
	}
	var none guestReadChallenge
	if none.verify(7, now, expires, Support, nil) != ErrAccess || none.verify(7, now, expires, Support, []uint64{4}) != ErrAccess ||
		none.verify(7, now, expires, Buyer, []uint64{1}) != nil || none.verify(7, now, expires, "unknown", nil) != ErrAccess {
		t.Fatal("no guest downgrade and no guest proof on the independent owner path")
	}
	c, err := b.challenge([]string{four})
	if err != nil || fmt.Sprintf("%+v|%#v|%s", b, proof, c) != "[REDACTED]|[REDACTED]|[REDACTED]" {
		t.Fatal("opaque guest proof formatting")
	}
}

func TestGuestReadProofOriginAndLockedDeadline(t *testing.T) {
	a, _, mem, s := supportTest(t)
	o := openSupport(t, s, a)
	now := mem.now
	for _, origin := range []string{
		"", "http://checkout.example.org", "https://CHECKOUT.example.org", "https://x@checkout.example.org",
		"https://checkout.example.org/", "https://checkout.example.org:", "https://checkout.example.org?x",
	} {
		if _, err := bindGuestRead(origin, a, o.ID, o.Key); err != ErrAccess {
			t.Fatal("accepted noncanonical authority")
		}
	}
	b, err := bindGuestRead(guestProofFixtureOrigin, a, o.ID, o.Key)
	if err != nil {
		t.Fatal("binding")
	}
	other, err := bindGuestRead("https://different.example.org", a, o.ID, o.Key)
	if err != nil {
		t.Fatal("other authority")
	}
	page := make([]Message, MaxReadMessages)
	visible := make([]uint64, MaxReadMessages)
	for i := range page {
		visible[i] = uint64(MaxMessagesPerTicket - MaxReadMessages + i + 1)
		page[i] = Message{Sequence: visible[i], Author: Support}
	}
	for _, lifetime := range []time.Duration{TicketTTL, 3 * time.Second} {
		expires := now.Add(lifetime)
		until := now.Add(min(lifetime, guestProofTTL))
		proof, err := b.snapshot(1, now, expires, MaxMessagesPerTicket-MaxReadMessages, page)
		if err != nil || len(proof.wire) > guestProofMaxBytes || guestProofMaxBytes > 1220 {
			t.Fatal("reply header budget")
		}
		c, err := b.challenge([]string{proof.wire})
		if err != nil || c.deadline != until.UnixMicro() ||
			c.verify(1, until.Add(-time.Microsecond), expires, Support, visible) != nil ||
			c.verify(1, until, expires, Support, visible) != ErrAccess ||
			c.verify(1, now, until.Add(-time.Microsecond), Support, visible) != ErrAccess {
			t.Fatal("locked time or exclusive ticket deadline")
		}
		wrong, err := other.challenge([]string{proof.wire})
		if err != nil || wrong.verify(1, now, expires, Support, visible) != ErrAccess {
			t.Fatal("proof accepted on another buyer origin")
		}
		fields := strings.Split(proof.wire, ".")
		for _, deadline := range []string{"", "0", "+1", "0" + fields[1], "18446744073709551616", "1797281020123456"} {
			altered := strings.Replace(proof.wire, "."+fields[1]+".", "."+deadline+".", 1)
			changed, err := b.challenge([]string{altered})
			if err == nil && changed.verify(1, now, expires, Support, visible) == nil {
				t.Fatal("altered deadline")
			}
		}
	}
	if _, err := b.snapshot(1, now, now, 0, nil); err != ErrAccess {
		t.Fatal("expired snapshot")
	}
	if _, err := b.snapshot(1, now, o.ExpiresAt, 0, nil); err != nil {
		t.Fatal("valid empty snapshot is allowed for observation")
	}
}

func TestGuestReadProofRejectsSameDeadlinePageSplice(t *testing.T) {
	a, _, mem, s := supportTest(t)
	o := openSupport(t, s, a)
	b, err := bindGuestRead(guestProofFixtureOrigin, a, o.ID, o.Key)
	if err != nil {
		t.Fatal("binding")
	}
	now, expires := mem.now, mem.now.Add(10*time.Second)
	first := make([]Message, MaxReadMessages)
	for i := range first {
		first[i] = Message{Sequence: uint64(i + 1), Author: Buyer}
	}
	first[23].Author = Support
	left, err := b.snapshot(1, now, expires, 0, first)
	if err != nil {
		t.Fatal("first snapshot")
	}
	right, err := b.snapshot(1, now.Add(time.Second), expires, 24, []Message{{Sequence: 25, Author: Support}})
	if err != nil {
		t.Fatal("second snapshot")
	}
	l, r := strings.Split(left.wire, "."), strings.Split(right.wire, ".")
	if len(l) != 6 || len(r) != 6 || l[1] != r[1] || l[2] == r[2] || l[3] == r[3] {
		t.Fatal("same expiry must not imply a shared page")
	}
	ok := func(raw string, seqs ...uint64) bool {
		c, err := b.challenge([]string{raw})
		return err == nil && c.verify(1, now.Add(2*time.Second), expires, Support, seqs) == nil
	}
	if !ok(left.wire, 24) || !ok(right.wire, 25) ||
		ok(left.wire+"."+strings.Join(r[4:], "."), 24, 25) ||
		ok(strings.Join(r[:4], ".")+"."+strings.Join(l[4:], ".")+"."+strings.Join(r[4:], "."), 24, 25) ||
		ok(strings.Join(l[:4], ".")+"."+strings.Join(r[4:], "."), 25) ||
		ok(strings.Join(l[:3], ".")+"."+r[3]) {
		t.Fatal("cross-page tag or binding accepted")
	}
}
