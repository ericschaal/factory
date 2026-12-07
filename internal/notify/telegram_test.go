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
	"unicode/utf8"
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

func TestWithoutUpdate(t *testing.T) {
	errDecode := errors.New("json: bad field")
	tests := map[string]struct {
		err     error
		wantMsg string
	}{
		"no id": {
			err:     fmt.Errorf("error decode update, %s, %w", `{"text":"secret"}`, errDecode),
			wantMsg: "error decode update, json: bad field",
		},
		"with id": {
			err:     fmt.Errorf("error decode update %d, skipped, %s, %w", 12, `{"text":"secret"}`, errDecode),
			wantMsg: "error decode update 12, skipped, json: bad field",
		},
		"request error": {
			err:     fmt.Errorf("error get updates, %w", errDecode),
			wantMsg: "error get updates, json: bad field",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			got := withoutUpdate(tc.err)
			if got.Error() != tc.wantMsg {
				t.Errorf("Error() = %q, want %q", got.Error(), tc.wantMsg)
			}
			if !errors.Is(got, errDecode) {
				t.Errorf("errors.Is(%v, %v) = false", got, errDecode)
			}
		})
	}
}

func TestScrubbedKeepsChain(t *testing.T) {
	errNotFound := errors.New("not found")
	tests := map[string]struct {
		err     error
		target  error
		wantMsg string
	}{
		"token in message": {
			err:     fmt.Errorf("post https://api/botSECRET/sendMessage: %w", context.Canceled),
			target:  context.Canceled,
			wantMsg: "post https://api/bot<token>/sendMessage: context canceled",
		},
		"no token in message": {
			err:     fmt.Errorf("getUpdates: %w", errNotFound),
			target:  errNotFound,
			wantMsg: "getUpdates: not found",
		},
		"long message": {
			err:     fmt.Errorf("SECRET %s: %w", strings.Repeat("x", maxErrLen), errNotFound),
			target:  errNotFound,
			wantMsg: "<token> " + strings.Repeat("x", maxErrLen-len("<token> ")-len(truncatedMark)) + truncatedMark,
		},
	}
	tg := &Telegram{Token: "SECRET"}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			got := tg.scrubbed(tc.err)
			if got.Error() != tc.wantMsg {
				t.Errorf("Error() = %q, want %q", got.Error(), tc.wantMsg)
			}
			if strings.Contains(got.Error(), "SECRET") {
				t.Errorf("token leaked: %q", got.Error())
			}
			if !errors.Is(got, tc.target) {
				t.Errorf("errors.Is(%v, %v) = false", got, tc.target)
			}
		})
	}
}

func TestTruncated(t *testing.T) {
	keep := maxErrLen - len(truncatedMark)
	tests := map[string]struct {
		msg, want string
	}{
		"short":        {msg: "short", want: "short"},
		"at cap":       {msg: strings.Repeat("a", maxErrLen), want: strings.Repeat("a", maxErrLen)},
		"over cap":     {msg: strings.Repeat("a", maxErrLen+1), want: strings.Repeat("a", keep) + truncatedMark},
		"mid-rune cut": {msg: strings.Repeat("a", keep-1) + "é" + strings.Repeat("a", maxErrLen), want: strings.Repeat("a", keep-1) + truncatedMark},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			got := truncated(tc.msg)
			if got != tc.want {
				t.Errorf("truncated() = %q, want %q", got, tc.want)
			}
			if len(got) > maxErrLen || !utf8.ValidString(got) {
				t.Errorf("%q: %d bytes or invalid UTF-8", got, len(got))
			}
		})
	}
}

func TestScrubbedPassesThrough(t *testing.T) {
	err := errors.New("botSECRET")
	tests := map[string]struct {
		tg  *Telegram
		err error
	}{
		"nil error":   {tg: &Telegram{Token: "SECRET"}, err: nil},
		"empty token": {tg: &Telegram{}, err: err},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if got := tc.tg.scrubbed(tc.err); got != tc.err { //nolint:errorlint // the same error value, not one that wraps it
				t.Errorf("scrubbed(%v) = %v, want it unchanged", tc.err, got)
			}
		})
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

func TestErrLimiter(t *testing.T) {
	type step struct {
		after time.Duration // since the previous step
		err   string
		want  []string // what reaches OnError
	}
	const decode = "error decode update 7, skipped, json: bad field"
	tests := map[string][]step{
		"first error reported": {
			{0, "error get updates, timeout", []string{"error get updates, timeout"}},
		},
		"repeats within the window suppressed": {
			{0, "error get updates, timeout", []string{"error get updates, timeout"}},
			{5 * time.Second, "error get updates, timeout", nil},
			{50 * time.Second, "error get updates, timeout", nil},
		},
		"repeat after the window reported with the count": {
			{0, "error get updates, timeout", []string{"error get updates, timeout"}},
			{5 * time.Second, "error get updates, timeout", nil},
			{5 * time.Second, "error get updates, timeout", nil},
			{time.Minute, "error get updates, timeout", []string{"error get updates, timeout (and 2 more like it in the last 1m10s)"}},
			{5 * time.Second, "error get updates, timeout", nil},
		},
		"repeat after a quiet window reported plainly": {
			{0, "error get updates, timeout", []string{"error get updates, timeout"}},
			{2 * time.Minute, "error get updates, timeout", []string{"error get updates, timeout"}},
		},
		"different error reported right away": {
			{0, "error get updates, timeout", []string{"error get updates, timeout"}},
			{5 * time.Second, "error get updates, refused", []string{"error get updates, refused"}},
		},
		"different error reported after the count held back": {
			{0, "error get updates, timeout", []string{"error get updates, timeout"}},
			{5 * time.Second, "error get updates, timeout", nil},
			{5 * time.Second, "error get updates, refused", []string{
				"error get updates, timeout (and 1 more like it in the last 10s)",
				"error get updates, refused",
			}},
			{5 * time.Second, "error get updates, refused", nil},
		},
		"decode errors never suppressed": {
			{0, decode, []string{decode}},
			{time.Second, decode, []string{decode}},
		},
	}
	for name, steps := range tests {
		t.Run(name, func(t *testing.T) {
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			l := &errLimiter{window: time.Minute, now: func() time.Time { return now }}
			for i, s := range steps {
				now = now.Add(s.after)
				var got []string
				l.report(errors.New(s.err), func(err error) { got = append(got, err.Error()) })
				if strings.Join(got, "\n") != strings.Join(s.want, "\n") {
					t.Errorf("step %d: reported %q, want %q", i, got, s.want)
				}
			}
		})
	}
}

func TestErrLimiterKeepsTheError(t *testing.T) {
	now := time.Now()
	l := &errLimiter{window: time.Minute, now: func() time.Time { return now }}
	base := errors.New("dial: refused")
	var got error
	for range 2 {
		l.report(fmt.Errorf("error get updates, %w", base), func(err error) { got = err })
	}
	now = now.Add(2 * time.Minute)
	l.report(fmt.Errorf("error get updates, %w", base), func(err error) { got = err })
	if !errors.Is(got, base) {
		t.Errorf("%v does not unwrap to the polling error", got)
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
