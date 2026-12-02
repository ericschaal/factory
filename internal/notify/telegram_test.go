package notify

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTelegram(t *testing.T) {
	var mu sync.Mutex
	var sent []map[string]any
	served := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/botTOKEN/") {
			http.Error(w, "bad token", 404)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		json.Unmarshal(b, &body)
		mu.Lock()
		defer mu.Unlock()
		switch strings.TrimPrefix(r.URL.Path, "/botTOKEN/") {
		case "sendMessage", "answerCallbackQuery":
			sent = append(sent, body)
			w.Write([]byte(`{"ok":true,"result":{}}`))
		case "getUpdates":
			if served {
				time.Sleep(50 * time.Millisecond)
				w.Write([]byte(`{"ok":true,"result":[]}`))
				return
			}
			served = true
			w.Write([]byte(`{"ok":true,"result":[
				{"update_id":1,"message":{"text":"intruder","chat":{"id":999}}},
				{"update_id":2,"message":{"text":"Go with B","chat":{"id":42},"reply_to_message":{"text":"[prysm] prysm-clq \"Retry\"\nquestion"}}},
				{"update_id":3,"callback_query":{"id":"cb","data":"ans|prysm|prysm-clq|A","message":{"text":"[prysm] prysm-clq","chat":{"id":42}}}}
			]}`))
		}
	}))
	defer srv.Close()

	tg := &Telegram{Token: "TOKEN", ChatID: 42, BaseURL: srv.URL}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := tg.Send(ctx, Message{Text: "hi", Options: []Option{{Label: "A", Data: "x"}}}); err != nil {
		t.Fatal(err)
	}
	ch := tg.Replies(ctx)
	r1, r2 := <-ch, <-ch
	if r1.Text != "Go with B" {
		t.Fatalf("other chats must be dropped; got %+v", r1)
	}
	if repo, bead, ok := ParseTag(r1.ReplyTo); !ok || repo != "prysm" || bead != "prysm-clq" {
		t.Fatalf("tag: %q %q %v", repo, bead, ok)
	}
	if r2.Data != "ans|prysm|prysm-clq|A" {
		t.Fatalf("button: %+v", r2)
	}
	mu.Lock()
	defer mu.Unlock()
	if sent[0]["chat_id"].(float64) != 42 || sent[0]["reply_markup"] == nil {
		t.Fatalf("send: %+v", sent[0])
	}
}

func TestTokenNotInErrors(t *testing.T) {
	tg := &Telegram{Token: "SECRET", BaseURL: "http://127.0.0.1:1"}
	err := tg.Send(context.Background(), Message{Text: "x"})
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("err %v", err)
	}
}
