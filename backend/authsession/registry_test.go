package authsession

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

type failedReader struct{}

func (failedReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestCapacityAbsoluteExpiryAndHashedStorage(t *testing.T) {
	now := time.Unix(1000, 0)
	r := NewWith(func() time.Time { return now }, rand.Reader)
	tokens := make([]string, Capacity)
	for i := range tokens {
		var err error
		tokens[i], err = r.Mint("synthetic-admin")
		if err != nil {
			t.Fatal(err)
		}
	}
	if token, err := r.Mint("synthetic-admin"); token != "" || !errors.Is(err, ErrCapacity) {
		t.Fatal("capacity must refuse without eviction")
	}
	for _, token := range tokens {
		session, reason := r.Lookup(token)
		if reason != "valid_token" || session.Admin != "synthetic-admin" {
			t.Fatal("capacity evicted active session")
		}
		if _, ok := r.entries[sha256.Sum256([]byte(token))]; !ok {
			t.Fatal("registry key is not token hash")
		}
	}
	now = now.Add(TTL - time.Nanosecond)
	if _, reason := r.Lookup(tokens[0]); reason != "valid_token" {
		t.Fatal("premature expiry")
	}
	now = now.Add(time.Nanosecond)
	if _, reason := r.Lookup(tokens[0]); reason != "expired_token" {
		t.Fatal("absolute expiry boundary")
	}
	if _, err := r.Mint("synthetic-admin"); err != nil || len(r.entries) != 1 {
		t.Fatal("lazy cleanup failed")
	}
}

func TestEntropyFailureAndCollisionNeverOverwrite(t *testing.T) {
	for _, reader := range []io.Reader{failedReader{}, strings.NewReader(strings.Repeat("x", 160))} {
		r := NewWith(time.Now, reader)
		first, firstErr := r.Mint("synthetic-admin")
		if firstErr != nil {
			if first != "" || len(r.entries) != 0 || !errors.Is(firstErr, ErrEntropy) {
				t.Fatal("entropy failure admitted")
			}
			continue
		}
		if token, err := r.Mint("other"); token != "" || !errors.Is(err, ErrEntropy) {
			t.Fatal("colliding entropy accepted")
		}
		if session, reason := r.Lookup(first); reason != "valid_token" || session.Admin != "synthetic-admin" {
			t.Fatal("collision overwrote first")
		}
	}
}

func TestConcurrentAdmissionAndLogoutIsolation(t *testing.T) {
	r := New()
	tokens := make(chan string, Capacity)
	errCh := make(chan error, Capacity)
	var wg sync.WaitGroup
	for i := 0; i < Capacity; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			token, err := r.Mint("synthetic-admin")
			if err != nil {
				errCh <- err
			} else {
				tokens <- token
			}
		}()
	}
	wg.Wait()
	close(tokens)
	close(errCh)
	for range errCh {
		t.Fatal("concurrent admission failed")
	}
	all := []string{}
	for token := range tokens {
		all = append(all, token)
	}
	if len(all) != Capacity {
		t.Fatal("session loss")
	}
	r.Revoke(all[0])
	r.Revoke(all[0])
	if _, reason := r.Lookup(all[0]); reason != "unknown_token" {
		t.Fatal("revoked token admitted")
	}
	for _, token := range all[1:] {
		if _, reason := r.Lookup(token); reason != "valid_token" {
			t.Fatal("logout revoked another session")
		}
	}
	for _, token := range []string{"", "synthetic-invalid", strings.Repeat("a", 65), strings.Repeat("A", 64)} {
		if _, reason := r.Lookup(token); reason == "valid_token" {
			t.Fatal("invalid shape admitted")
		}
	}
	r.Credential.Lock()
	r.RevokeAll()
	r.Credential.Unlock()
	for _, token := range all {
		if _, reason := r.Lookup(token); reason == "valid_token" {
			t.Fatal("revoke-all failed")
		}
	}
}

// A blank administrator must not be minted into a formally valid bearer:
// later Project ownership checks cannot safely interpret such a principal.
// Refusal must happen before entropy use, expiry cleanup, or session mutation.
func TestMintBlankAdministratorFailsClosedWithoutStateChange(t *testing.T) {
	now := time.Unix(1000, 0)
	entropy := strings.NewReader(strings.Repeat("a", 32) + strings.Repeat("b", 32))
	r := NewWith(func() time.Time { return now }, entropy)
	for _, admin := range []string{"", " ", "\t\r\n", "\u00a0"} {
		token, err := r.Mint(admin)
		if token != "" || !errors.Is(err, ErrInvalidAdmin) {
			t.Fatal("blank principal minted a bearer")
		}
		if err.Error() != "auth session administrator required" {
			t.Fatal("invalid administrator error is not fixed and private")
		}
		if len(r.entries) != 0 || entropy.Len() != 64 {
			t.Fatal("blank principal consumed entropy or changed the registry")
		}
	}

	// Valid identities are not normalized, including meaningful surrounding
	// whitespace, and the ordinary session shape and explicit logout survive.
	token, err := r.Mint(" synthetic-admin ")
	if err != nil || len(token) != 64 || entropy.Len() != 32 {
		t.Fatal("healthy admission failed after invalid identities")
	}
	if session, reason := r.Lookup(token); reason != "valid_token" || session.Admin != " synthetic-admin " {
		t.Fatal("healthy bearer lost its exact administrator identity")
	}

	// Even with an expired old session, an invalid Mint is not permitted to
	// mutate cleanup state; the next legitimate admission can recover.
	now = now.Add(TTL)
	if invalid, err := r.Mint(""); invalid != "" || !errors.Is(err, ErrInvalidAdmin) || len(r.entries) != 1 || entropy.Len() != 32 {
		t.Fatal("invalid expiry-boundary Mint changed state")
	}
	recovered, err := r.Mint("synthetic-admin")
	if err != nil || len(recovered) != 64 || recovered == token || entropy.Len() != 0 {
		t.Fatal("healthy retry did not reclaim expired capacity")
	}
	if _, reason := r.Lookup(token); reason != "unknown_token" {
		t.Fatal("expired session was not purged on healthy admission")
	}
	if session, reason := r.Lookup(recovered); reason != "valid_token" || session.Admin != "synthetic-admin" {
		t.Fatal("recovered bearer was not granted to the intended administrator")
	}
	r.Revoke(recovered)
	if _, reason := r.Lookup(recovered); reason != "unknown_token" {
		t.Fatal("logout after recovery failed")
	}
}

func TestMintWithPrincipalBindsImmutablePrincipal(t *testing.T) {
	r := New()
	const principal PrincipalID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	token, err := r.MintWithPrincipal("operator", principal)
	if err != nil {
		t.Fatal("valid server principal refused")
	}
	session, reason := r.Lookup(token)
	if reason != "valid_token" || session.Admin != "operator" || session.PrincipalID != principal {
		t.Fatal("session did not retain immutable principal")
	}
	for _, invalid := range []PrincipalID{"", PrincipalID(strings.Repeat("A", 64)), PrincipalID(strings.Repeat("a", 63)), PrincipalID(strings.Repeat("g", 64))} {
		if token, err := r.MintWithPrincipal("operator", invalid); token != "" || !errors.Is(err, ErrInvalidAdmin) {
			t.Fatal("invalid principal admitted")
		}
	}
}

func TestUnknownCredentialCommitQuarantinesRegistry(t *testing.T) {
	r := New()
	const principal PrincipalID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	a, err := r.MintWithPrincipal("operator", principal)
	if err != nil {
		t.Fatal("initial principal admission")
	}
	b, err := r.MintWithPrincipal("operator", principal)
	if err != nil {
		t.Fatal("second principal admission")
	}
	r.Credential.Lock()
	r.QuarantineCredentials()
	r.Credential.Unlock()
	if !r.CredentialsQuarantined() || len(r.entries) != 0 {
		t.Fatal("unknown outcome retained session authority")
	}
	for _, token := range []string{a, b} {
		if _, reason := r.Lookup(token); reason == "valid_token" {
			t.Fatal("old session survived quarantine")
		}
		r.Revoke(token)
	}
	r.Credential.Lock()
	r.RevokeAll()
	r.Credential.Unlock()
	if token, err := r.MintWithPrincipal("operator", principal); token != "" || !errors.Is(err, ErrCredentialQuarantined) {
		t.Fatal("ordinary revoke reopened principal admission")
	}
	if token, err := r.Mint("operator"); token != "" || !errors.Is(err, ErrCredentialQuarantined) {
		t.Fatal("legacy mint reopened admission")
	}
	// A new registry has no old sessions. A controlled database recovery
	// and ordinary startup are separately required before replacing it.
	recovered := New()
	if _, reason := recovered.Lookup(a); reason == "valid_token" || recovered.CredentialsQuarantined() {
		t.Fatal("fresh registry retained old authority")
	}
	if _, err := recovered.MintWithPrincipal("operator", principal); err != nil {
		t.Fatal("fresh registry refused healthy principal")
	}
}

func TestOwnerCredentialGenerationIsBoundAndNotALegacyPrincipal(t *testing.T) {
	now := time.Unix(2000, 0)
	entropy := strings.NewReader(strings.Repeat("a", 32) + strings.Repeat("b", 32))
	r := NewWith(func() time.Time { return now }, entropy)
	for _, gen := range []int64{0, -1} {
		if token, err := r.MintAtOwnerGeneration("fixture-owner", gen); token != "" ||
			!errors.Is(err, ErrInvalidGeneration) || len(r.entries) != 0 || entropy.Len() != 64 {
			t.Fatal("invalid generation mutated session authority")
		}
	}
	legacy, err := r.Mint("fixture-owner")
	if err != nil {
		t.Fatal("legacy control mint failed")
	}
	owner, err := r.MintAtOwnerGeneration("fixture-owner", 7)
	if err != nil || owner == legacy {
		t.Fatal("generation mint failed")
	}
	if s, gen, why := r.LookupOwnerGeneration(legacy); s != (Session{}) || gen != 0 || why != "unknown_token" {
		t.Fatal("legacy session crossed the generation boundary")
	}
	if s, why := r.Lookup(owner); s != (Session{}) || why != "unknown_token" {
		t.Fatal("generation session crossed into legacy authorization")
	}
	if s, gen, why := r.LookupOwnerGeneration(owner); gen != 7 || why != "valid_token" ||
		s.Admin != "fixture-owner" || s.PrincipalID != "" || !s.Expires.Equal(now.Add(TTL)) {
		t.Fatal("session did not retain exact generation and absolute expiry")
	}
	now = now.Add(TTL)
	if s, gen, why := r.LookupOwnerGeneration(owner); s != (Session{}) || gen != 0 || why != "expired_token" {
		t.Fatal("expired session retained owner credentials")
	}
}
