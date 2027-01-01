package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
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
				{"update_id":2,"message":{"message_id":2,"date":1,"text":"Go with B","chat":{"id":42},"reply_to_message":{"text":"❓ Your call Retry\nKeep it?\n[prysm] prysm-clq"}}},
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
	if err := tg.Send(ctx, Message{Text: "<b>hi</b>", HTML: true, Options: []Option{{Label: "A", Data: "x"}}}); err != nil {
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
	if sent[0]["chat_id"] != "42" || sent[0]["parse_mode"] != "HTML" || !strings.Contains(sent[0]["reply_markup"], `[[{"text":"A","callback_data":"x"}]]`) {
		t.Fatalf("send: %+v", sent[0])
	}
}

// tokenLeaker answers every call with a non-JSON body holding the token; the
// library copies such a body into its error.
func tokenLeaker(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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

// htmlPage answers every call with a long HTML error page holding the token,
// with a marker near its end; the library copies such a body into its error.
func htmlPage(t *testing.T) *httptest.Server {
	t.Helper()
	page := "<html><body>" + strings.Repeat("<p>Bad Gateway SECRET</p>", 200) + "END-OF-PAGE</body></html>"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte(page))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func checkCapped(t *testing.T, err error) {
	t.Helper()
	msg := err.Error()
	if len(msg) > maxErrLen || !strings.HasSuffix(msg, truncatedMark) {
		t.Errorf("message of %d bytes not cut to %d: %q", len(msg), maxErrLen, msg)
	}
	if strings.Contains(msg, "END-OF-PAGE") || strings.Contains(msg, "SECRET") {
		t.Errorf("body or token leaked: %q", msg)
	}
}

func TestLongBodyCappedInSend(t *testing.T) {
	srv := htmlPage(t)
	tg := &Telegram{Token: "SECRET", ChatID: 42, BaseURL: srv.URL}
	err := tg.Send(context.Background(), Message{Text: "x"})
	if err == nil {
		t.Fatal("no error")
	}
	checkCapped(t, err)
	if !strings.HasPrefix(err.Error(), "telegram sendMessage: ") {
		t.Errorf("prefix lost: %q", err.Error())
	}
}

func TestLongBodyCappedInOnError(t *testing.T) {
	srv := htmlPage(t)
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
		checkCapped(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("no polling error reported")
	}
}

// TestUpdateNotInOnError serves two updates that do not decode, one without an
// id and one with, each carrying a marker from another chat.
func TestUpdateNotInOnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/getUpdates") {
			w.Write([]byte(`{"ok":true,"result":{}}`))
			return
		}
		w.Write([]byte(`{"ok":true,"result":[
			{"message":"secret from another chat"},
			{"update_id":7,"message":"secret from another chat"}
		]}`))
	}))
	defer srv.Close()
	errs := make(chan error, 100)
	tg := &Telegram{Token: "TOKEN", ChatID: 42, BaseURL: srv.URL,
		OnError: func(err error) {
			select {
			case errs <- err:
			default:
			}
		}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tg.Replies(ctx)
	want := map[string]bool{
		"error decode update, json: cannot unmarshal":            false,
		"error decode update 7, skipped, json: cannot unmarshal": false,
	}
	timeout := time.After(5 * time.Second)
	for seen := 0; seen < len(want); {
		select {
		case err := <-errs:
			if strings.Contains(err.Error(), "secret") {
				t.Fatalf("update leaked: %v", err)
			}
			var typeErr *json.UnmarshalTypeError
			if !errors.As(err, &typeErr) {
				t.Errorf("%v does not unwrap to the decode error", err)
			}
			for prefix, ok := range want {
				if !ok && strings.HasPrefix(err.Error(), prefix) {
					want[prefix] = true
					seen++
				}
			}
		case <-timeout:
			t.Fatalf("decode errors not all reported: %v", want)
		}
	}
}

func TestTelegramThreads(t *testing.T) {
	var mu sync.Mutex
	var replyTo []string
	id := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(1 << 20)
		mu.Lock()
		defer mu.Unlock()
		replyTo = append(replyTo, r.FormValue("reply_parameters"))
		id++
		fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d,"date":1,"chat":{"id":42}}}`, id)
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "threads.json")
	ctx := context.Background()
	send := func(tg *Telegram, thread string) {
		if err := tg.Send(ctx, Message{Text: "x", Thread: thread}); err != nil {
			t.Fatal(err)
		}
	}
	tg := &Telegram{Token: "TOKEN", ChatID: 42, BaseURL: srv.URL, ThreadsPath: path}
	send(tg, "[prysm] prysm-a") // 1: starts the thread
	send(tg, "[prysm] prysm-b") // 2: starts another
	send(tg, "[prysm] prysm-a") // 3: replies to 1
	send(tg, "")                // 4: no thread
	// A restarted dispatcher keeps the threads.
	send(&Telegram{Token: "TOKEN", ChatID: 42, BaseURL: srv.URL, ThreadsPath: path}, "[prysm] prysm-b") // 5: replies to 2

	mu.Lock()
	defer mu.Unlock()
	want := []string{"", "", `{"message_id":1,"allow_sending_without_reply":true}`, "", `{"message_id":2,"allow_sending_without_reply":true}`}
	for i := range want {
		if replyTo[i] != want[i] {
			t.Errorf("message %d: reply_parameters %q, want %q", i+1, replyTo[i], want[i])
		}
	}
}

// TestPollClientOutlastsPoll records the timeout getUpdates asks Telegram to
// hold a poll for, and checks the HTTP client waits longer by the margin.
func TestPollClientOutlastsPoll(t *testing.T) {
	polled := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/getUpdates") && r.ParseMultipartForm(1<<20) == nil {
			select {
			case polled <- r.FormValue("timeout"):
			default:
			}
		}
		w.Write([]byte(`{"ok":true,"result":[]}`))
	}))
	defer srv.Close()
	tg := &Telegram{Token: "TOKEN", ChatID: 42, BaseURL: srv.URL}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tg.Replies(ctx)
	select {
	case got := <-polled:
		secs, err := strconv.Atoi(got)
		if err != nil {
			t.Fatalf("getUpdates timeout %q: %v", got, err)
		}
		client := pollTimeout + pollClientMargin
		if held := time.Duration(secs) * time.Second; client-held < pollClientMargin {
			t.Errorf("client waits %s for a poll Telegram holds %s; want a margin of at least %s", client, held, pollClientMargin)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no getUpdates")
	}
	if pollClientMargin < 10*time.Second {
		t.Errorf("pollClientMargin = %s, want at least 10s", pollClientMargin)
	}
}

// TestSendClassifiesFailures checks which failed sends are worth another
// try: only those where Telegram could not be reached or refused for now.
func TestSendClassifiesFailures(t *testing.T) {
	answerAfter := func(status int, retryAfter, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			w.WriteHeader(status)
			w.Write([]byte(body))
		}
	}
	answer := func(status int, body string) http.HandlerFunc { return answerAfter(status, "", body) }
	tests := []struct {
		name    string
		handler http.HandlerFunc
		retry   bool
		after   time.Duration
	}{
		{name: "connection dropped", retry: true,
			handler: func(w http.ResponseWriter, _ *http.Request) {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					conn.Close()
				}
			}},
		{name: "rate limit with a delay", retry: true, after: 7 * time.Second,
			handler: answer(429, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 7","parameters":{"retry_after":7}}`)},
		{name: "rate limit with a negative delay", retry: true,
			handler: answer(429, `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":-10000000000}}`)},
		{name: "rate limit with a negative delay and one in the header", retry: true, after: 5 * time.Minute,
			handler: answerAfter(429, "300", `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":-10000000000}}`)},
		{name: "rate limit with the longest delay", retry: true, after: 9223372036 * time.Second,
			handler: answer(429, `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":9223372036}}`)},
		{name: "rate limit with a delay past the longest", retry: true,
			handler: answer(429, `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":9223372037}}`)},
		{name: "rate limit with a delay that would wrap and one in the header", retry: true, after: 5 * time.Minute,
			handler: answerAfter(429, "300", `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":9223372036854775807}}`)},
		{name: "rate limit from a proxy", retry: true,
			handler: answer(429, "slow down SECRET")},
		{name: "rate limit from a proxy with a delay", retry: true, after: 5 * time.Minute,
			handler: answerAfter(429, "300", "slow down SECRET")},
		{name: "unavailable behind a proxy with a delay", retry: true, after: 5 * time.Minute,
			handler: answerAfter(503, "300", "<html>Service Unavailable SECRET</html>")},
		{name: "unavailable behind a proxy with an unreadable delay", retry: true,
			handler: answerAfter(503, "soon", "<html>Service Unavailable SECRET</html>")},
		{name: "rate limit with a longer delay in the header", retry: true, after: 5 * time.Minute,
			handler: answerAfter(429, "300", `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 7","parameters":{"retry_after":7}}`)},
		{name: "rejection with a delay in the header",
			handler: answerAfter(400, "300", `{"ok":false,"error_code":400,"description":"Bad Request"}`)},
		{name: "server error", retry: true,
			handler: answer(500, `{"ok":false,"error_code":500,"description":"Internal Server Error SECRET"}`)},
		{name: "gateway error page", retry: true,
			handler: answer(502, "<html>Bad Gateway SECRET</html>")},
		{name: "bad request",
			handler: answer(400, `{"ok":false,"error_code":400,"description":"Bad Request: can't parse entities SECRET"}`)},
		{name: "unauthorized",
			handler: answer(401, `{"ok":false,"error_code":401,"description":"Unauthorized"}`)},
		{name: "forbidden",
			handler: answer(403, `{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`)},
		{name: "chat not found",
			handler: answer(404, `{"ok":false,"error_code":404,"description":"Not Found"}`)},
		{name: "unreadable answer to a delivered request",
			handler: answer(200, "gateway says SECRET")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(tt.handler)
			defer srv.Close()
			tg := &Telegram{Token: "SECRET", ChatID: 42, BaseURL: srv.URL}
			err := tg.Send(context.Background(), Message{Text: "x"})
			if err == nil {
				t.Fatal("no error")
			}
			if strings.Contains(err.Error(), "SECRET") {
				t.Errorf("token leaked: %v", err)
			}
			if !strings.HasPrefix(err.Error(), "telegram sendMessage: ") {
				t.Errorf("prefix lost: %q", err.Error())
			}
			var retry *RetryableError
			if got := errors.As(err, &retry); got != tt.retry {
				t.Fatalf("retryable = %v, want %v: %v", got, tt.retry, err)
			}
			if tt.retry && retry.After != tt.after {
				t.Errorf("After = %s, want %s", retry.After, tt.after)
			}
		})
	}
}

// A send that gets no answer because its context ended is not retried: the
// caller gave up, the channel did not fail.
func TestSendCanceledIsNotRetryable(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	tg := &Telegram{Token: "SECRET", ChatID: 42, BaseURL: srv.URL}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	err := tg.Send(ctx, Message{Text: "x"})
	var retry *RetryableError
	if err == nil || errors.As(err, &retry) {
		t.Fatalf("err = %v, want a failure that is not retryable", err)
	}
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("err = %v, want context.Canceled without the token", err)
	}
}

// Telegram took the message and only saving its thread failed: sending it
// again would show it twice, so the error is not retryable.
func TestThreadSaveErrorIsNotRetryable(t *testing.T) {
	sends := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sends++
		w.Write([]byte(`{"ok":true,"result":{"message_id":1,"date":1,"chat":{"id":42}}}`))
	}))
	defer srv.Close()
	tg := &Telegram{Token: "TOKEN", ChatID: 42, BaseURL: srv.URL,
		ThreadsPath: filepath.Join(t.TempDir(), "missing-dir", "threads.json")}
	err := tg.Send(context.Background(), Message{Text: "x", Thread: "[prysm] prysm-a"})
	if err == nil || !strings.Contains(err.Error(), "sent, but its thread was not saved") {
		t.Fatalf("err = %v, want the thread-save error", err)
	}
	var retry *RetryableError
	if errors.As(err, &retry) {
		t.Errorf("thread-save error is retryable: %v", err)
	}
	if sends != 1 {
		t.Errorf("sendMessage called %d times, want 1", sends)
	}
}
