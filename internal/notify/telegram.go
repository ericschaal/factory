package notify

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

// KeychainService is the keychain item holding the bot token:
//
//	security add-generic-password -s factory-telegram -a bot -w <token>
const KeychainService = "factory-telegram"

// TokenFromKeychain reads the bot token from the macOS keychain.
func TokenFromKeychain() (string, error) {
	out, err := exec.Command("security", "find-generic-password", "-s", KeychainService, "-w").Output()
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
}

func (t *Telegram) newBot(opts ...bot.Option) (*bot.Bot, error) {
	opts = append([]bot.Option{
		bot.WithSkipGetMe(),
		bot.WithAllowedUpdates(bot.AllowedUpdates{"message", "callback_query"}),
		bot.WithErrorsHandler(func(err error) {
			if t.OnError != nil {
				t.OnError(t.scrubbed(err))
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

// scrubbed keeps the token out of error messages and logs.
func (t *Telegram) scrubbed(err error) error {
	if err == nil || t.Token == "" {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), t.Token, "<token>"))
}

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
	// Reply buttons on one row, links under them.
	var replies, links []models.InlineKeyboardButton
	for _, o := range m.Options {
		if o.URL != "" {
			links = append(links, models.InlineKeyboardButton{Text: o.Label, URL: o.URL})
		} else {
			replies = append(replies, models.InlineKeyboardButton{Text: o.Label, CallbackData: o.Data})
		}
	}
	var rows [][]models.InlineKeyboardButton
	for _, row := range [][]models.InlineKeyboardButton{replies, links} {
		if len(row) > 0 {
			rows = append(rows, row)
		}
	}
	if len(rows) > 0 {
		p.ReplyMarkup = &models.InlineKeyboardMarkup{InlineKeyboard: rows}
	}
	if _, err := b.SendMessage(ctx, p); err != nil {
		return fmt.Errorf("telegram sendMessage: %w", t.scrubbed(err))
	}
	return nil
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
