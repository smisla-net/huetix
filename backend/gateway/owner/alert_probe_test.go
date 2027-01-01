package owner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type probeTransport func(*http.Request) (*http.Response, error)

func (fn probeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }
func TestOperatorAlertProbeOnlySavedChannel(t *testing.T) {
	var gate alertProbeGate
	now := time.Now()
	if !gate.admit(now) || gate.admit(now.Add(time.Second)) || !gate.admit(now.Add(30*time.Second)) {
		t.Fatal("probe not bounded")
	}
	key := make([]byte, 32)
	box, err := botCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	prefs := workspacePrefs{Enabled: true, Chat: "-1002048017012", ChannelOptions: ChannelOptions{Topic: "43", Recipients: []string{"123456"}}}
	sealed := box.Seal(nil, nil, []byte("123456:"+strings.Repeat("a", 30)), []byte(":"+prefs.Chat))
	calls := 0
	wantText := "Huetix · Проверка канала уведомлений"
	client := &http.Client{Transport: probeTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		var message struct {
			Text  string `json:"text"`
			Chat  string `json:"chat_id"`
			Topic int    `json:"message_thread_id"`
		}
		if r.URL.Host != "api.telegram.org" || json.NewDecoder(r.Body).Decode(&message) != nil || message.Chat != "-1002048017012" || message.Topic != 43 || message.Text != wantText {
			t.Fatal("incorrect test destination")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}, nil
	})}
	check := func(want bool) {
		t.Helper()
		if sendOperatorTest(context.Background(), client, key, prefs, sealed) != want {
			t.Fatal("unexpected test outcome")
		}
	}
	check(true)
	prefs.Locale, wantText = "en", "Huetix · Notification channel test"
	check(true)
	prefs.Locale, wantText = "zh", "Huetix · 通知频道测试"
	check(true)
	prefs.Paused = true
	check(false)
	prefs.Paused = false
	prefs.Enabled = false
	check(false)
	prefs.Enabled = true
	prefs.Chat = "12345"
	check(false)
	if calls != 3 {
		t.Fatal("unexpected outbound requests")
	}
}
