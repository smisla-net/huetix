package telegramdelivery

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

const credentialFixture = "4503599627370495:does_not_authenticate_0123456789"

type credentialRoundTrip func(*http.Request) (*http.Response, error)

func (f credentialRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func credentialClient(rt credentialRoundTrip) *Transport {
	tr := NewTransport()
	tr.client.Transport = rt
	return tr
}

func credentialResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func fixtureCredential(t *testing.T) Token {
	t.Helper()
	token, err := NewToken(credentialFixture)
	if err != nil {
		t.Fatal("synthetic token refused")
	}
	return token
}

func TestValidateCredentialFixedBotAPICall(t *testing.T) {
	production := NewTransport()
	wire, ok := production.client.Transport.(*http.Transport)
	if !ok || wire.Proxy != nil || wire.TLSClientConfig == nil || wire.TLSClientConfig.InsecureSkipVerify || production.client.Jar != nil {
		t.Fatal("production credential egress configuration is not closed")
	}
	calls := 0
	tr := credentialClient(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != http.MethodPost || req.URL.Scheme != "https" || req.URL.Host != "api.telegram.org" ||
			req.URL.Path != "/bot"+credentialFixture+"/getMe" || req.URL.RawQuery != "" || req.URL.Fragment != "" || req.URL.User != nil ||
			req.GetBody != nil || len(req.Header) != 1 || req.Header.Get("Content-Type") != "application/json" {
			t.Fatal("unexpected fixed Bot API request")
		}
		deadline, ok := req.Context().Deadline()
		if !ok || time.Until(deadline) > credentialCheckTimeout {
			t.Fatal("credential request deadline missing or unbounded")
		}
		defer req.Body.Close()
		body, err := io.ReadAll(req.Body)
		if err != nil || string(body) != "{}" {
			t.Fatal("unexpected credential request body")
		}
		return credentialResponse(http.StatusOK, `{"ok":true,"result":{"id":4503599627370495,"is_bot":true,"username":"ignored","active_usernames":["ignored"]}}`), nil
	})
	id, err := tr.ValidateCredential(context.Background(), fixtureCredential(t))
	if err != nil || id != 1<<52-1 || calls != 1 {
		t.Fatal("failed to verify exact integral bot identity")
	}
}

func TestValidateCredentialRefusesUnprovenReply(t *testing.T) {
	const valid = `{"ok":true,"result":{"id":4503599627370495,"is_bot":true}}`
	const unavailable = "unavailable"
	const rejected = "rejected"
	for _, tc := range []struct {
		name   string
		status int
		body   string
		expect string
	}{
		{"missing_ok", 200, `{"result":{}}`, unavailable},
		{"string_ok", 200, `{"ok":"true","result":{}}`, unavailable},
		{"false_success", 200, `{"ok":false,"error_code":401}`, unavailable},
		{"duplicate_ok", 200, `{"ok":false,"ok":true,"result":{"id":4503599627370495,"is_bot":true}}`, unavailable},
		{"duplicate_bot_id", 200, `{"ok":true,"result":{"id":1,"id":4503599627370495,"is_bot":true}}`, unavailable},
		{"casefolded_bot_id", 200, `{"ok":true,"result":{"ID":4503599627370495,"is_bot":true}}`, unavailable},
		{"trailing_value", 200, valid + "{}", unavailable},
		{"null_result", 200, `{"ok":true,"result":null}`, unavailable},
		{"missing_bot_flag", 200, `{"ok":true,"result":{"id":4503599627370495}}`, unavailable},
		{"null_bot_flag", 200, `{"ok":true,"result":{"id":4503599627370495,"is_bot":null}}`, unavailable},
		{"string_bot_flag", 200, `{"ok":true,"result":{"id":4503599627370495,"is_bot":"true"}}`, unavailable},
		{"not_bot", 200, `{"ok":true,"result":{"id":4503599627370495,"is_bot":false}}`, unavailable},
		{"nominal_id_differs", 200, `{"ok":true,"result":{"id":4503599627370494,"is_bot":true}}`, rejected},
		{"string_id", 200, `{"ok":true,"result":{"id":"4503599627370495","is_bot":true}}`, unavailable},
		{"fraction_id", 200, `{"ok":true,"result":{"id":4503599627370495.0,"is_bot":true}}`, unavailable},
		{"exponent_id", 200, `{"ok":true,"result":{"id":4503599627370495e0,"is_bot":true}}`, unavailable},
		{"zero_id", 200, `{"ok":true,"result":{"id":0,"is_bot":true}}`, unavailable},
		{"negative_id", 200, `{"ok":true,"result":{"id":-4503599627370495,"is_bot":true}}`, unavailable},
		{"out_of_range_id", 200, `{"ok":true,"result":{"id":4503599627370496,"is_bot":true}}`, unavailable},
		{"status_conflicts", 401, valid, unavailable},
		{"error_conflicts", 200, `{"ok":true,"error_code":0,"result":{"id":4503599627370495,"is_bot":true}}`, unavailable},
		{"typed_unauthorized", 401, `{"ok":false,"error_code":401,"description":"ignored"}`, rejected},
		{"ambiguous_unauthorized", 401, `{"ok":false,"error_code":"401"}`, unavailable},
		{"rate_limited", 429, `{"ok":false,"error_code":429,"parameters":{"retry_after":1}}`, unavailable},
		{"provider_outage", 503, valid, unavailable},
		{"oversized_valid_prefix", 200, valid + strings.Repeat(" ", maxCredentialReply), unavailable},
		{"invalid_utf8", 200, valid[:len(valid)-2] + ",\"username\":\"\xff\"}}", unavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			tr := credentialClient(func(*http.Request) (*http.Response, error) {
				calls++
				return credentialResponse(tc.status, tc.body), nil
			})
			want := ErrCredentialCheckUnavailable
			if tc.expect == rejected {
				want = ErrCredential
			}
			id, err := tr.ValidateCredential(context.Background(), fixtureCredential(t))
			if id != 0 || err != want || calls != 1 {
				t.Fatal("incorrect sanitized result or request count")
			}
		})
	}
}

func TestValidateCredentialNeverFollowsRedirectOrLeaksFailure(t *testing.T) {
	token := fixtureCredential(t)
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		calls := 0
		tr := credentialClient(func(*http.Request) (*http.Response, error) {
			calls++
			resp := credentialResponse(status, "")
			resp.Header.Set("Location", "https://example.invalid/no")
			return resp, nil
		})
		if id, err := tr.ValidateCredential(context.Background(), token); id != 0 || err != ErrCredentialCheckUnavailable || calls != 1 {
			t.Fatal("redirect not closed")
		}
	}
	calls := 0
	tr := credentialClient(func(req *http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("synthetic transport error includes " + req.URL.String())
	})
	if id, err := tr.ValidateCredential(context.Background(), token); id != 0 || err != ErrCredentialCheckUnavailable || calls != 1 {
		t.Fatal("transport error not sanitized or unexpectedly retried")
	}
}

func TestValidateCredentialAdmissionAndCancellation(t *testing.T) {
	token := fixtureCredential(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	tr := credentialClient(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("unexpected network call")
	})
	if id, err := tr.ValidateCredential(context.Background(), Token{}); id != 0 || err != ErrCredential {
		t.Fatal("empty token admitted")
	}
	if id, err := tr.ValidateCredential(ctx, token); id != 0 || err != ErrCredentialCheckUnavailable || calls != 0 {
		t.Fatal("canceled credential check admitted")
	}
	if id, err := (*Transport)(nil).ValidateCredential(context.Background(), token); id != 0 || err != ErrCredentialCheckUnavailable {
		t.Fatal("missing transport admitted")
	}

	inFlight, stop := context.WithCancel(context.Background())
	defer stop()
	tr = credentialClient(func(*http.Request) (*http.Response, error) {
		calls++
		stop()
		return credentialResponse(200, `{"ok":true,"result":{"id":4503599627370495,"is_bot":true}}`), nil
	})
	if id, err := tr.ValidateCredential(inFlight, token); id != 0 || err != ErrCredentialCheckUnavailable || calls != 1 {
		t.Fatal("canceled in-flight credential check accepted")
	}
}
