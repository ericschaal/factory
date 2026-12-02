package notify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTelegram(t *testing.T) {
	var mu sync.Mutex
	var sent []map[string]string
	served := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/botTOKEN/") {
			http.Error(w, "bad token", 404)
			return
		}
		body := map[string]string{}
		if r.ParseMultipartForm(1<<20) == nil {
			for k, v := range r.MultipartForm.Value {
				body[k] = v[0]
			}
		}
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
				{"update_id":1,"message":{"message_id":1,"date":1,"text":"intruder","chat":{"id":999}}},
				{"update_id":2,"message":{"message_id":2,"date":1,"text":"Go with B","chat":{"id":42},"reply_to_message":{"text":"❓ Your call: Retry\nKeep it?\n[prysm] prysm-clq"}}},
				{"update_id":3,"callback_query":{"id":"cb","data":"ans|prysm|prysm-clq|A","message":{"message_id":7,"date":1,"text":"[prysm] prysm-clq","chat":{"id":42}}}},
				{"update_id":4,"callback_query":{"id":"cb2","data":"other","message":{"message_id":8,"date":0,"chat":{"id":999}}}},
				{"update_id":5,"callback_query":{"id":"cb3","data":"old","message":{"message_id":9,"date":0,"chat":{"id":42}}}}
			]}`))
		}
	}))
	defer srv.Close()

	tg := &Telegram{Token: "TOKEN", ChatID: 42, BaseURL: srv.URL}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := tg.Send(ctx, Message{Text: "hi", Options: []Option{{Label: "A", Data: "x"}, {Label: "Open PR", URL: "https://pr"}}}); err != nil {
		t.Fatal(err)
	}
	ch := tg.Replies(ctx)
	r1, r2, r3 := <-ch, <-ch, <-ch
	if r1.Text != "Go with B" {
		t.Fatalf("other chats must be dropped; got %+v", r1)
	}
	if repo, bead, ok := ParseTag(r1.ReplyTo); !ok || repo != "prysm" || bead != "prysm-clq" {
		t.Fatalf("tag: %q %q %v", repo, bead, ok)
	}
	if r2.Data != "ans|prysm|prysm-clq|A" {
		t.Fatalf("button: %+v", r2)
	}
	if r3.Data != "old" || r3.ReplyTo != "" {
		t.Fatalf("inaccessible button (the one from chat 999 must be dropped): %+v", r3)
	}
	mu.Lock()
	defer mu.Unlock()
	// Reply buttons on the first row, the link on the second.
	if sent[0]["chat_id"] != "42" || !strings.Contains(sent[0]["reply_markup"], `[[{"text":"A","callback_data":"x"}],[{"text":"Open PR","url":"https://pr"}]]`) {
		t.Fatalf("send: %+v", sent[0])
	}
}

// tokenLeaker answers every call with a non-JSON body holding the token; the
// library copies such a body into its error.
func tokenLeaker(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("gateway says SECRET"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestTokenNotInErrors(t *testing.T) {
	srv := tokenLeaker(t)
	tg := &Telegram{Token: "SECRET", ChatID: 42, BaseURL: srv.URL}
	err := tg.Send(context.Background(), Message{Text: "x"})
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("err %v", err)
	}
}

func TestTokenNotInOnError(t *testing.T) {
	srv := tokenLeaker(t)
	errs := make(chan error, 1)
	tg := &Telegram{Token: "SECRET", ChatID: 42, BaseURL: srv.URL,
		OnError: func(err error) {
			select {
			case errs <- err:
			default:
			}
		}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tg.Replies(ctx)
	select {
	case err := <-errs:
		if strings.Contains(err.Error(), "SECRET") {
			t.Fatalf("token leaked: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no polling error reported")
	}
}
