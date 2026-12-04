package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/ericschaal/factory/internal/sh"
)

// KeychainService is the keychain item holding the bot token:
//
//	security add-generic-password -s factory-telegram -a bot -w <token>
const KeychainService = "factory-telegram"

// TokenFromKeychain reads the bot token from the macOS keychain.
func TokenFromKeychain() (string, error) {
	out, err := sh.Command(context.Background(), "security", "find-generic-password", "-s", KeychainService, "-w").Output()
	if err != nil {
		return "", fmt.Errorf("no Telegram token in the keychain (service %q): %w", KeychainService, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// Telegram is a private bot that talks to one chat. It long-polls for
// updates, so the laptop needs no public address.
type Telegram struct {
	Token  string
	ChatID int64
	// BaseURL is https://api.telegram.org unless a test overrides it.
	BaseURL string
	// OnError reports polling errors; nil drops them.
	OnError func(error)
	// ThreadsPath keeps each thread's first message id across restarts;
	// "" keeps them in memory only.
	ThreadsPath string

	mu      sync.Mutex
	threads map[string]int // Message.Thread to the id of its first message
}

// pollTimeout is how long getUpdates asks Telegram to hold an idle poll
// (the library sends it less one second), and pollClientMargin is how much
// longer the HTTP client waits for the answer. The library's default sets
// both to one minute, so an idle poll that Telegram holds for the full time
// fails on the client whenever the network adds about a second, and is
// reported as an error.
const (
	pollTimeout      = 50 * time.Second
	pollClientMargin = 20 * time.Second
)

func (t *Telegram) newBot(opts ...bot.Option) (*bot.Bot, error) {
	limit := &errLimiter{window: errRepeatWindow, now: time.Now}
	opts = append([]bot.Option{
		bot.WithSkipGetMe(),
		bot.WithHTTPClient(pollTimeout, &http.Client{Timeout: pollTimeout + pollClientMargin}),
		bot.WithAllowedUpdates(bot.AllowedUpdates{"message", "callback_query"}),
		bot.WithErrorsHandler(func(err error) {
			if t.OnError != nil {
				limit.report(t.scrubbed(withoutUpdate(err)), t.OnError)
			}
		}),
	}, opts...)
	if t.BaseURL != "" {
		opts = append(opts, bot.WithServerURL(t.BaseURL))
	}
	b, err := bot.New(t.Token, opts...)
	if err != nil {
		return nil, t.scrubbed(err)
	}
	return b, nil
}

// errRepeatWindow is how long an error repeated by the polling loop stays
// quiet: during an outage the library retries every few seconds and reports
// each failure.
const errRepeatWindow = time.Minute

// errLimiter passes an error on at once, then holds back the same message
// for its window and passes on the next one after it with the count it held
// back. A different message passes at once, after the count held back of
// the one before; so does an undecodable update, as each is a lost update.
type errLimiter struct {
	window time.Duration
	now    func() time.Time

	mu         sync.Mutex
	last       error
	since      time.Time // when last was passed on
	suppressed int
}

func (l *errLimiter) report(err error, out func(error)) {
	if strings.HasPrefix(err.Error(), decodeUpdatePrefix) {
		out(err)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	same := l.last != nil && err.Error() == l.last.Error()
	if same && now.Sub(l.since) < l.window {
		l.suppressed++
		return
	}
	reported := err
	if l.suppressed > 0 {
		held := fmt.Errorf("%w (and %d more like it in the last %s)", l.last, l.suppressed, now.Sub(l.since).Round(time.Second))
		if same {
			reported = held
		} else {
			out(held)
		}
	}
	l.last, l.since, l.suppressed = err, now, 0
	out(reported)
}

// maxErrLen caps the length of an error message leaving the package: the
// library copies a whole non-JSON response body, such as a proxy's HTML
// error page, into its error.
const maxErrLen = 300

// truncatedMark ends a message cut to maxErrLen.
const truncatedMark = "… (truncated)"

// scrubbed keeps the token out of error messages and logs, and cuts the
// message to maxErrLen.
func (t *Telegram) scrubbed(err error) error {
	if err == nil {
		return nil
	}
	orig := err.Error()
	msg := orig
	if t.Token != "" {
		msg = strings.ReplaceAll(msg, t.Token, "<token>")
	}
	msg = truncated(msg)
	if msg == orig {
		return err
	}
	return &scrubbedErr{msg: msg, err: err}
}

// truncated cuts msg on a rune boundary so that, with truncatedMark, it
// fits in maxErrLen bytes.
func truncated(msg string) string {
	if len(msg) <= maxErrLen {
		return msg
	}
	n := maxErrLen - len(truncatedMark)
	for n > 0 && !utf8.RuneStart(msg[n]) {
		n--
	}
	return msg[:n] + truncatedMark
}

// decodeUpdatePrefix starts the errors go-telegram/bot's getUpdates reports
// for an update it cannot decode: "error decode update, <raw>, <err>" or
// "error decode update <id>, skipped, <raw>, <err>". It is tied to that
// wording; TestUpdateNotInOnError fails if an upgrade changes it.
const decodeUpdatePrefix = "error decode update"

// withoutUpdate drops the raw update from a decode error: updates come from
// any chat the bot is in, so their text and senders stay out of the logs.
// The message keeps the update id and the decode error, which names only
// the field and type, and the error still unwraps to the original.
func withoutUpdate(err error) error {
	msg := err.Error()
	decodeErr := errors.Unwrap(err)
	if !strings.HasPrefix(msg, decodeUpdatePrefix) || decodeErr == nil {
		return err
	}
	head := decodeUpdatePrefix
	var id int64
	if _, e := fmt.Sscanf(msg, decodeUpdatePrefix+" %d, skipped,", &id); e == nil {
		head = fmt.Sprintf("%s %d, skipped", decodeUpdatePrefix, id)
	}
	return &scrubbedErr{msg: head + ", " + decodeErr.Error(), err: err}
}

// scrubbedErr shows a message without the token or a raw update, or cut
// short, but still unwraps to the original error, so errors.Is and errors.As
// reach it.
type scrubbedErr struct {
	msg string
	err error
}

func (e *scrubbedErr) Error() string { return e.msg }
func (e *scrubbedErr) Unwrap() error { return e.err }

// Send posts a message, with one button per option.
func (t *Telegram) Send(ctx context.Context, m Message) error {
	b, err := t.newBot()
	if err != nil {
		return err
	}
	p := &bot.SendMessageParams{
		ChatID:             t.ChatID,
		Text:               m.Text,
		LinkPreviewOptions: &models.LinkPreviewOptions{IsDisabled: bot.True()},
	}
	if m.HTML {
		p.ParseMode = models.ParseModeHTML
	}
	if id := t.threadRoot(m.Thread); id != 0 {
		// The lead may have deleted the first message; post anyway.
		p.ReplyParameters = &models.ReplyParameters{MessageID: id, AllowSendingWithoutReply: true}
	}
	if len(m.Options) > 0 {
		var row []models.InlineKeyboardButton
		for _, o := range m.Options {
			row = append(row, models.InlineKeyboardButton{Text: o.Label, CallbackData: o.Data})
		}
		p.ReplyMarkup = &models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{row}}
	}
	sent, err := b.SendMessage(ctx, p)
	if err != nil {
		return t.scrubbed(fmt.Errorf("telegram sendMessage: %w", err))
	}
	if p.ReplyParameters == nil && m.Thread != "" {
		if err := t.setThreadRoot(m.Thread, sent.ID); err != nil {
			return fmt.Errorf("sent, but its thread was not saved: %w", err)
		}
	}
	return nil
}

// threadRoot returns the id of the thread's first message, or 0 for none.
func (t *Telegram) threadRoot(thread string) int {
	if thread == "" {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.loadThreads()
	return t.threads[thread]
}

func (t *Telegram) setThreadRoot(thread string, id int) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.loadThreads()
	t.threads[thread] = id
	if t.ThreadsPath == "" {
		return nil
	}
	b, err := json.Marshal(t.threads)
	if err != nil {
		return err
	}
	tmp := t.ThreadsPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, t.ThreadsPath)
}

// loadThreads reads the saved threads once. A missing or unreadable file
// starts empty: the next message about each thread starts it again.
func (t *Telegram) loadThreads() {
	if t.threads != nil {
		return
	}
	t.threads = map[string]int{}
	if t.ThreadsPath == "" {
		return
	}
	b, err := os.ReadFile(t.ThreadsPath)
	if err == nil {
		err = json.Unmarshal(b, &t.threads)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) && t.OnError != nil {
		t.OnError(fmt.Errorf("%s: %w", t.ThreadsPath, err))
	}
	if t.threads == nil {
		t.threads = map[string]int{}
	}
}

// Replies long-polls for updates. Only the configured chat is heard; anything
// else is dropped.
func (t *Telegram) Replies(ctx context.Context) <-chan Reply {
	ch := make(chan Reply)
	emit := func(r Reply) {
		select {
		case ch <- r:
		case <-ctx.Done():
		}
	}
	go func() {
		defer close(ch)
		b, err := t.newBot(
			bot.WithNotAsyncHandlers(), // keep replies in order
			bot.WithDefaultHandler(func(ctx context.Context, b *bot.Bot, u *models.Update) {
				if r, ok := t.toReply(ctx, b, u); ok {
					emit(r)
				}
			}),
		)
		if err != nil {
			if t.OnError != nil {
				t.OnError(err)
			}
			return
		}
		b.Start(ctx)
	}()
	return ch
}

func (t *Telegram) toReply(ctx context.Context, b *bot.Bot, u *models.Update) (Reply, bool) {
	switch {
	case u.Message != nil:
		if u.Message.Chat.ID != t.ChatID {
			return Reply{}, false
		}
		r := Reply{Text: u.Message.Text}
		if u.Message.ReplyToMessage != nil {
			r.ReplyTo = u.Message.ReplyToMessage.Text
		}
		return r, true
	case u.CallbackQuery != nil:
		cb := u.CallbackQuery
		// Telegram sends an old or deleted message as inaccessible: it has
		// a chat but no text.
		var chat int64
		var text string
		switch {
		case cb.Message.Message != nil:
			chat, text = cb.Message.Message.Chat.ID, cb.Message.Message.Text
		case cb.Message.InaccessibleMessage != nil:
			chat = cb.Message.InaccessibleMessage.Chat.ID
		}
		if chat != t.ChatID {
			return Reply{}, false
		}
		_, _ = b.AnswerCallbackQuery(ctx, &bot.AnswerCallbackQueryParams{CallbackQueryID: cb.ID})
		return Reply{Data: cb.Data, ReplyTo: text}, true
	}
	return Reply{}, false
}
