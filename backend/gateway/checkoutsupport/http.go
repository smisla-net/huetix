package checkoutsupport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	supportPathPrefix  = "/pay/checkout/"
	supportCookieName  = "__Secure-Huetix-Checkout-Support"
	supportMaxWireBody = 16384
)

// CheckoutResolver derives the real project and exact saved checkout from
// an already-admitted trade on this buyer origin. Never accept a supplied
// project or unauthenticated account lookup as a substitute. Return a zero
// Scope with ErrCapacity or ErrUnavailable only for a service-level refusal
// made before looking up the invoice. Lookup failures remain ErrAccess.
type CheckoutResolver func(context.Context, string) (Scope, error)

type GuestHTTPConfig struct {
	Origin  string
	Resolve CheckoutResolver
	// IngressAdmitted, when set, requires proof from the host router's
	// already-verified ingress for every request, including direct TLS.
	// Leave nil for the original physical-TLS path; never derive it from a
	// request header or assign r.TLS to represent an upstream connection.
	IngressAdmitted func(*http.Request) bool
	// Admits new activity for this exact saved checkout under independent
	// installation/project limits; it cannot affect payment readiness.
	Admit func(context.Context, Scope) error
}

type guestHTTP struct {
	s                 *Service
	origin, authority string
	resolve           CheckoutResolver
	ingressAdmitted   func(*http.Request) bool
	admit             func(context.Context, Scope) error
	localLimit        chan struct{}
}

// NewGuestHTTP returns a dormant handler. It neither listens nor mounts a
// route. With no trusted host-router proof it accepts physical TLS only.
func NewGuestHTTP(s *Service, c GuestHTTPConfig) (http.Handler, error) {
	u, err := url.Parse(c.Origin)
	if s == nil || c.Resolve == nil || c.Admit == nil || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil ||
		u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || u.Opaque != "" ||
		u.String() != c.Origin || !validSupportAuthority(u) {
		return nil, ErrInvalid
	}
	return &guestHTTP{s: s, origin: c.Origin, authority: u.Host, resolve: c.Resolve, ingressAdmitted: c.IngressAdmitted, admit: c.Admit, localLimit: make(chan struct{}, 8)}, nil
}

func validSupportAuthority(u *url.URL) bool {
	h := u.Hostname()
	if h == "" || h != strings.ToLower(h) || strings.ContainsAny(h, " %\\") || strings.HasSuffix(h, ".") {
		return false
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != p {
			return false
		}
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		// A loopback direct TLS test installation is supported without
		// trusting arbitrary IP-literal public checkout origins.
		return addr.IsLoopback() && addr.Zone() == ""
	}
	if len(h) > 253 || !strings.Contains(h, ".") || strings.ContainsAny(h, ":[]") || net.ParseIP(h) != nil {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, b := range label {
			if !(b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-') {
				return false
			}
		}
	}
	return true
}

func (h *guestHTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r == nil || r.URL == nil || !h.admittedTransport(r) || r.Host != h.authority || r.URL.Host != "" || r.URL.Scheme != "" ||
		r.URL.Opaque != "" || r.URL.RawPath != "" || r.URL.Fragment != "" || !h.admittedOrigin(r) || !strings.HasPrefix(r.URL.Path, supportPathPrefix) {
		supportError(w, ErrAccess)
		return
	}
	suffix := strings.TrimPrefix(r.URL.Path, supportPathPrefix)
	trade, path, ok := strings.Cut(suffix, "/")
	if !ok || !tradePattern.MatchString(trade) || !(path == "support/open" && r.Method == http.MethodPost ||
		path == GuestLifecyclePath && r.Method == http.MethodGet && h.s.lifecycleEnabled() ||
		path == "support/messages" && (r.Method == http.MethodGet || r.Method == http.MethodPost)) {
		supportError(w, ErrAccess)
		return
	}
	after, ok := parseSupportCursor(r, path)
	if !ok {
		supportError(w, ErrInvalid)
		return
	}
	if len(r.TransferEncoding) != 0 {
		supportError(w, ErrInvalid)
		return
	}
	var keyText, body string
	if r.Method == http.MethodGet || path == "support/open" {
		if r.ContentLength != 0 {
			supportError(w, ErrInvalid)
			return
		}
	} else {
		var valid bool
		keyText, body, valid = parseSupportMessage(w, r)
		if !valid {
			supportError(w, ErrInvalid)
			return
		}
	}
	// Reject repeated path-scoped cookie names rather than following the
	// first cookie selected by a sibling path or third-party response.
	cookies := r.CookiesNamed(supportCookieName)
	if len(cookies) > 1 {
		supportError(w, ErrAccess)
		return
	}
	var id TicketID
	var guest GuestKey
	if len(cookies) == 1 {
		a, b, found := strings.Cut(cookies[0].Value, ".")
		var idErr, keyErr error
		id, idErr = ParseTicketID(a)
		guest, keyErr = ParseGuestKey(b)
		if !found || idErr != nil || keyErr != nil {
			supportError(w, ErrAccess)
			return
		}
	} else if path != "support/open" {
		supportError(w, ErrAccess)
		return
	}
	select {
	case h.localLimit <- struct{}{}:
		defer func() { <-h.localLimit }()
	default:
		supportError(w, ErrUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	scope, err := h.resolve(ctx, trade)
	if err != nil || !scope.valid() || scope.Trade() != trade {
		if scope == (Scope{}) && (err == ErrCapacity || err == ErrUnavailable) {
			supportError(w, err)
		} else {
			supportError(w, ErrAccess)
		}
		return
	}
	if err = h.admit(ctx, scope); err != nil {
		supportError(w, err)
		return
	}
	switch {
	case path == GuestLifecyclePath:
		h.lifecycleV1(ctx, w, r, scope, id, guest)
	case path == "support/open":
		if len(cookies) == 1 {
			if _, e := h.s.GuestRead(ctx, scope, id, guest, 0); e == nil {
				supportJSON(w, http.StatusOK, struct {
					Opened bool `json:"opened"`
				}{true})
				return
			} else if h.s.lifecycleEnabled() || !errors.Is(e, ErrAccess) {
				// An expired/retired v3 capability is not a new chat.
				// An explicitly new, cookie-free action is required.
				supportError(w, e)
				return
			}
		}
		opened, e := h.s.Open(ctx, scope)
		if e != nil {
			supportError(w, e)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: supportCookieName, Value: opened.ID.String() + "." + opened.Key.Token(),
			Path: supportPathPrefix + trade + "/support/", Expires: opened.ExpiresAt, MaxAge: int(TicketTTL.Seconds()),
			Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
		supportJSON(w, http.StatusCreated, struct {
			Opened bool `json:"opened"`
		}{true})
	case r.Method == http.MethodGet:
		var out []Message
		var e error
		want := r.Header.Values(GuestReadProofHeader)
		pair, _ := r.Context().Value(receiptSnapshotKey{}).(*GuestReadReceiptPair)
		if len(want) == 0 || pair == nil || pair.base != h || pair.read == nil {
			out, e = h.s.GuestRead(ctx, scope, id, guest, after)
		} else {
			site := r.Header.Values("Sec-Fetch-Site")
			if len(want) != 1 || want[0] != guestProofVersion || len(site) != 1 || site[0] != "same-origin" {
				supportError(w, ErrAccess)
				return
			}
			binding, err := bindGuestRead(h.origin, scope, id, guest)
			if err != nil {
				supportError(w, ErrAccess)
				return
			}
			var clock guestReadClock
			out, e = h.s.readPage(ctx, scope, id, guest, nil, after, &clock)
			if e == nil {
				var proof guestReadProof
				proof, e = binding.snapshot(clock.epoch, clock.now, clock.expires, after, out)
				if e == nil {
					w.Header().Set(GuestReadProofHeader, proof.wire)
				}
			}
		}
		if e != nil {
			supportError(w, e)
			return
		}
		messages := make([]supportMessage, 0, len(out))
		for _, m := range out {
			messages = append(messages, projectSupportMessage(m))
		}
		supportJSON(w, http.StatusOK, struct {
			Messages []supportMessage `json:"messages"`
		}{messages})
	default:
		out, e := h.s.GuestSend(ctx, scope, id, guest, keyText, body)
		if e != nil {
			supportError(w, e)
			return
		}
		supportJSON(w, http.StatusOK, projectSupportMessage(out))
	}
}

func (h *guestHTTP) admittedTransport(r *http.Request) bool {
	if h.ingressAdmitted != nil {
		return h.ingressAdmitted(r)
	}
	return r.TLS != nil
}

func (h *guestHTTP) admittedOrigin(r *http.Request) bool {
	orig := r.Header.Values("Origin")
	if r.Method == http.MethodPost && (len(orig) != 1 || orig[0] != h.origin) {
		return false
	}
	if len(orig) > 1 || (len(orig) == 1 && orig[0] != h.origin) {
		return false
	}
	site := r.Header.Values("Sec-Fetch-Site")
	return len(site) == 0 || (len(site) == 1 && site[0] == "same-origin")
}

func parseSupportCursor(r *http.Request, path string) (uint64, bool) {
	target := r.URL.Path
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	if r.RequestURI != target || r.URL.ForceQuery {
		return 0, false
	}
	if r.URL.RawQuery == "" {
		return 0, true
	}
	if r.Method != "GET" || path != "support/messages" || !strings.HasPrefix(r.URL.RawQuery, "after=") {
		return 0, false
	}
	raw := strings.TrimPrefix(r.URL.RawQuery, "after=")
	if len(raw) > 2 || raw == "" {
		return 0, false
	}
	n, err := strconv.ParseUint(raw, 10, 8)
	return n, err == nil && strconv.FormatUint(n, 10) == raw && n <= MaxMessagesPerTicket
}

func parseSupportMessage(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	if r.Body == nil || r.ContentLength <= 0 || r.ContentLength > supportMaxWireBody || len(r.Header.Values("Content-Type")) != 1 {
		return "", "", false
	}
	typ, p, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || typ != "application/json" || (len(p) != 0 && (len(p) != 1 || !strings.EqualFold(p["charset"], "utf-8"))) {
		return "", "", false
	}
	wire, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, supportMaxWireBody))
	if readErr != nil || int64(len(wire)) != r.ContentLength || !utf8.Valid(wire) {
		return "", "", false
	}
	dec := json.NewDecoder(bytes.NewReader(wire))
	tok, e := dec.Token()
	if e != nil || tok != json.Delim('{') {
		return "", "", false
	}
	fields := map[string]string{}
	for dec.More() {
		token, e := dec.Token()
		key, ok := token.(string)
		if e != nil || !ok || !(key == "request_key" || key == "text") {
			return "", "", false
		}
		if _, dupe := fields[key]; dupe {
			return "", "", false
		}
		val, e := dec.Token()
		raw, ok := val.(string)
		if e != nil || !ok {
			return "", "", false
		}
		fields[key] = raw
	}
	tok, e = dec.Token()
	if e != nil || tok != json.Delim('}') || len(fields) != 2 {
		return "", "", false
	}
	if _, e = dec.Token(); !errors.Is(e, io.EOF) {
		return "", "", false
	}
	return fields["request_key"], fields["text"], true
}

type supportMessage struct {
	Sequence uint64    `json:"seq"`
	Author   Author    `json:"author"`
	Content  string    `json:"text"`
	At       time.Time `json:"at"`
}

func projectSupportMessage(m Message) supportMessage {
	return supportMessage{m.Sequence, m.Author, m.Content, m.At}
}
func supportJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
func supportError(w http.ResponseWriter, e error) {
	status, code := http.StatusServiceUnavailable, "support_unavailable"
	switch {
	case errors.Is(e, ErrAccess):
		status, code = http.StatusNotFound, "support_not_found"
	case errors.Is(e, ErrInvalid):
		status, code = http.StatusBadRequest, "invalid_support_message"
	case errors.Is(e, ErrCapacity):
		status, code = http.StatusTooManyRequests, "support_capacity"
	case errors.Is(e, ErrConflict):
		status, code = http.StatusConflict, "support_message_conflict"
	}
	supportJSON(w, status, struct {
		Code string `json:"code"`
	}{code})
}
