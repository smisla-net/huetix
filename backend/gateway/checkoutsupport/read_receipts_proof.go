package checkoutsupport

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	GuestReadProofHeader = "X-Huetix-Checkout-Support-Read-Proof"
	guestProofVersion    = "v2"
	guestProofTTL        = 90 * time.Second
	guestProofTagBytes   = 43 // SHA-256 MAC in unpadded base64url
	guestProofMinBytes   = len(guestProofVersion) + 3 + guestProofTagBytes + 1 + 22
	guestProofMaxBytes   = guestProofMinBytes + 18 + MaxReadMessages*(4+guestProofTagBytes)
)

// The guest credential remains in the web adapter. Neither it nor a
// database guest digest appears in this proof. No proof is SQL data.
type guestReadBinding struct{ key [sha256.Size]byte }
type guestReadProof struct{ wire string }
type guestReadChallenge struct {
	binding  guestReadBinding
	proof    guestReadProof
	deadline int64
	nonce    [16]byte
}

func (guestReadBinding) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "[REDACTED]") }
func (guestReadProof) Format(f fmt.State, _ rune)   { _, _ = io.WriteString(f, "[REDACTED]") }
func (guestReadChallenge) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, "[REDACTED]")
}

func receiptMAC(key [sha256.Size]byte, fields ...[]byte) [sha256.Size]byte {
	mac := hmac.New(sha256.New, key[:])
	var size [4]byte
	for _, field := range fields {
		// All callers supply fixed-size or independently bounded fields.
		binary.BigEndian.PutUint32(size[:], uint32(len(field)))
		_, _ = mac.Write(size[:])
		_, _ = mac.Write(field)
	}
	var out [sha256.Size]byte
	copy(out[:], mac.Sum(nil))
	return out
}

func validReceiptOrigin(origin string) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Scheme == "https" && u.Host != "" && origin == "https://"+u.Host &&
		!strings.HasSuffix(u.Host, ":") && validSupportAuthority(u)
}

// origin is the admitted checkout origin from guestHTTP, never a request
// header. A different ticket or guest key on the same order changes the key.
func bindGuestRead(origin string, scope Scope, id TicketID, key GuestKey) (guestReadBinding, error) {
	if !validReceiptOrigin(origin) || !scope.valid() || !validKey16(id.value) || key == (GuestKey{}) {
		return guestReadBinding{}, ErrAccess
	}
	return guestReadBinding{key: receiptMAC(key.raw, []byte("huetix-checkout-support-read-key-v2"),
		[]byte(origin), []byte(scope.project), []byte(scope.trade), []byte(id.value))}, nil
}

func (b guestReadBinding) tag(epoch, deadline int64, nonce [16]byte, seq uint64) string {
	var e, d [8]byte
	binary.BigEndian.PutUint64(e[:], uint64(epoch))
	binary.BigEndian.PutUint64(d[:], uint64(deadline))
	sum := receiptMAC(b.key, []byte("huetix-checkout-support-visible-v2"), []byte(Buyer), []byte(Support),
		e[:], d[:], nonce[:], []byte{byte(seq)})
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// Sequence zero binds the observing GET to a specific snapshot's ticket.
// A POST additionally binds each explicit incoming seq. It never infers
// skipped rows, grants access, or establishes that a human saw the screen.
func (b guestReadBinding) encode(epoch, deadline int64, nonce [16]byte, seqs []uint64) (guestReadProof, error) {
	if b == (guestReadBinding{}) || epoch <= 0 || deadline <= 0 || nonce == ([16]byte{}) || len(seqs) > MaxReadMessages {
		return guestReadProof{}, ErrAccess
	}
	var out strings.Builder
	out.WriteString(guestProofVersion + ".")
	out.WriteString(strconv.FormatInt(deadline, 10))
	out.WriteByte('.')
	out.WriteString(base64.RawURLEncoding.EncodeToString(nonce[:]))
	out.WriteByte('.')
	out.WriteString(b.tag(epoch, deadline, nonce, 0))
	var last uint64
	for _, seq := range seqs {
		if seq <= last || seq > MaxMessagesPerTicket || seq-seqs[0] >= MaxReadMessages {
			return guestReadProof{}, ErrAccess
		}
		out.WriteByte('.')
		out.WriteString(strconv.FormatUint(seq, 10))
		out.WriteByte('.')
		out.WriteString(b.tag(epoch, deadline, nonce, seq))
		last = seq
	}
	return guestReadProof{wire: out.String()}, nil
}

// Use only the successfully committed GuestRead page and its own locked
// epoch, database time and expiry. Never sign a ticket from a second GET.
func (b guestReadBinding) snapshot(epoch int64, now, expires time.Time, after uint64, page []Message) (guestReadProof, error) {
	if !now.Before(expires) || now.UnixMicro() <= 0 || after > MaxMessagesPerTicket || len(page) > MaxReadMessages {
		return guestReadProof{}, ErrAccess
	}
	seqs := make([]uint64, 0, len(page))
	for i, m := range page {
		if m.Sequence != after+uint64(i)+1 || m.Sequence > MaxMessagesPerTicket ||
			(m.Author != Support && m.Author != Buyer) {
			return guestReadProof{}, ErrAccess
		}
		if m.Author == Support {
			seqs = append(seqs, m.Sequence)
		}
	}
	deadline := min(now.Add(guestProofTTL).UnixMicro(), expires.UnixMicro())
	if deadline <= now.UnixMicro() {
		return guestReadProof{}, ErrAccess
	}
	// Two pages can have exactly the same clamped deadline. Bind every
	// returned tag, including sequence zero, to this response only.
	var nonce [16]byte
	if _, err := io.ReadFull(rand.Reader, nonce[:]); err != nil || nonce == ([16]byte{}) {
		return guestReadProof{}, ErrUnavailable
	}
	return b.encode(epoch, deadline, nonce, seqs)
}

func (b guestReadBinding) challenge(values []string) (guestReadChallenge, error) {
	var zero guestReadChallenge
	if b == (guestReadBinding{}) || len(values) != 1 ||
		len(values[0]) < guestProofMinBytes || len(values[0]) > guestProofMaxBytes {
		return zero, ErrAccess
	}
	prefix, rest, ok := strings.Cut(values[0], ".")
	raw, rest, separated := strings.Cut(rest, ".")
	if !ok || !separated || prefix != guestProofVersion || len(raw) == 0 || len(raw) > 19 {
		return zero, ErrAccess
	}
	deadline, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || deadline <= 0 || strconv.FormatInt(deadline, 10) != raw {
		return zero, ErrAccess
	}
	page, _, ok := strings.Cut(rest, ".")
	if !ok || len(page) != 22 {
		return zero, ErrAccess
	}
	var nonce [16]byte
	n, err := base64.RawURLEncoding.Strict().Decode(nonce[:], []byte(page))
	if err != nil || n != len(nonce) || nonce == ([16]byte{}) || base64.RawURLEncoding.EncodeToString(nonce[:]) != page {
		return zero, ErrAccess
	}
	return guestReadChallenge{binding: b, proof: guestReadProof{wire: strings.Clone(values[0])},
		deadline: deadline, nonce: nonce}, nil
}

// Check under the active policy and ticket locks AFTER authentication.
// Caller supplies current database time, not a client-asserted timestamp.
// The owner path has independent session/CSRF/Ticket checks and rejects
// guest proofs. The buyer has no legacy or missing-proof fallback.
func (c guestReadChallenge) verify(epoch int64, now, expires time.Time, incoming Author, visible []uint64) error {
	if epoch <= 0 || now.UnixMicro() <= 0 || !now.Before(expires) {
		return ErrAccess
	}
	if incoming == Buyer && c == (guestReadChallenge{}) {
		return nil
	}
	if incoming != Support || c.deadline <= now.UnixMicro() || c.deadline > expires.UnixMicro() ||
		c.deadline > now.Add(guestProofTTL).UnixMicro() {
		return ErrAccess
	}
	// Strict base64url without ever decoding untrusted tags. Exact equality
	// to a regenerated canonical form rejects padding, alternative last bits,
	// delimiters, duplicate or reordered seqs, and whitespace including CR/LF.
	expected, err := c.binding.encode(epoch, c.deadline, c.nonce, visible)
	if err != nil || !hmac.Equal([]byte(c.proof.wire), []byte(expected.wire)) {
		return ErrAccess
	}
	return nil
}
