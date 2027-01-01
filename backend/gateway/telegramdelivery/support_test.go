package telegramdelivery

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestSupportCardAndReceipt(t *testing.T) {
	for _, tt := range []struct {
		locale, chatType, waiting, answered string
		chat, topic                         int64
	}{
		{"ru", "private", "Нужен ответ", "Ответили", 233, 0},
		{"en", "group", "Needs a reply", "Replied", -512, 0},
		{"zh-CN", "supergroup", "请在 Huetix 中回复", "已在 Huetix 中回复", -881, 66},
	} {
		t.Run(tt.locale, func(t *testing.T) {
			_, r, tok := fixture()
			r.Kind = "support.message"
			r.Locale = tt.locale
			r.ChatID = tt.chat
			r.ThreadID = tt.topic
			at := time.Date(2026, 12, 14, 11, 28, 0, 0, time.UTC)
			editID := int64(0)
			badID, wrongThread, flood := false, false, false
			posts := 0
			tr := fake(func(req *http.Request) (*http.Response, error) {
				posts++
				var p map[string]any
				if err := json.NewDecoder(req.Body).Decode(&p); err != nil {
					t.Fatal(err)
				}
				msg, _ := p["text"].(string)
				method, want, fields := "/sendMessage", tt.waiting, 2
				if editID != 0 {
					method, want, fields = "/editMessageText", tt.answered, 3
					if p["message_id"] != float64(editID) {
						t.Fatal("wrong edit id")
					}
				} else if tt.topic != 0 {
					fields++
					if p["message_thread_id"] != float64(tt.topic) {
						t.Fatal("wrong topic")
					}
				}
				if len(p) != fields || p["chat_id"] != float64(tt.chat) || !strings.HasSuffix(req.URL.Path, method) || req.Method != "POST" ||
					!strings.Contains(msg, want) || !strings.Contains(msg, "#AABB1-1290C") || !strings.Contains(msg, "2026-12-14 11:28 UTC") ||
					strings.Contains(msg, "http") || strings.Contains(msg, "/reply") || strings.Contains(msg, "prj_") || strings.Contains(msg, "?") {
					t.Fatal("unsafe or malformed alert")
				}
				if flood {
					return response(429, `{"ok":false,"error_code":429,"parameters":{"retry_after":12}}`), nil
				}
				res := map[string]any{"chat": map[string]any{"id": tt.chat, "type": tt.chatType}, "text": msg, "message_id": 57}
				if tt.topic != 0 {
					res["message_thread_id"] = tt.topic
				}
				if wrongThread {
					res["message_thread_id"] = 999
				}
				if badID {
					res["message_id"] = 58
				}
				ack, _ := json.Marshal(map[string]any{"ok": true, "result": res})
				return response(200, string(ack)), nil
			})
			send := func() Outcome { return tr.Support(context.Background(), r, tok, "AABB1-1290C", at, editID) }
			if o := send(); o.State != Delivered || o.MessageID != 57 {
				t.Fatal(o)
			}
			editID = 57
			if o := send(); o.State != Delivered || o.MessageID != 57 {
				t.Fatal(o)
			}
			badID = true
			if o := send(); o.State != Unknown {
				t.Fatal("accepted wrong card")
			}
			badID, wrongThread = false, true
			if o := send(); o.State != Unknown {
				t.Fatal("accepted wrong topic")
			}
			flood = true
			if o := send(); o.State != Retry || o.RetryAfter != 12*time.Second {
				t.Fatal(o)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if tr.Support(ctx, r, tok, "AABB1-1290C", at, editID).State != Unknown {
				t.Fatal("cancelled job")
			}
			if tr.Support(context.Background(), r, tok, "https://private.example", at, 0).State != Failed || posts != 5 {
				t.Fatal("unexpected POST")
			}
		})
	}
}
