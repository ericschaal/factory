package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"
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
	Client  *http.Client
	// OnError reports polling errors; nil drops them.
	OnError func(error)
}

func (t *Telegram) url(method string) string {
	base := t.BaseURL
	if base == "" {
		base = "https://api.telegram.org"
	}
	return fmt.Sprintf("%s/bot%s/%s", base, t.Token, method)
}

func (t *Telegram) call(ctx context.Context, method string, body any, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url(method), bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	c := t.Client
	if c == nil {
		c = &http.Client{Timeout: 70 * time.Second}
	}
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("telegram %s: %s", method, scrub(err.Error(), t.Token))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var env struct {
		OK          bool            `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("telegram %s: %s", method, resp.Status)
	}
	if !env.OK {
		return fmt.Errorf("telegram %s: %s", method, env.Description)
	}
	if out != nil {
		return json.Unmarshal(env.Result, out)
	}
	return nil
}

// scrub keeps the token out of error messages and logs.
func scrub(s, token string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "<token>")
}

// Send posts a message, with one button per option.
func (t *Telegram) Send(ctx context.Context, m Message) error {
	body := map[string]any{"chat_id": t.ChatID, "text": m.Text, "disable_web_page_preview": true}
	if len(m.Options) > 0 {
		var row []map[string]string
		for _, o := range m.Options {
			row = append(row, map[string]string{"text": o.Label, "callback_data": o.Data})
		}
		body["reply_markup"] = map[string]any{"inline_keyboard": [][]map[string]string{row}}
	}
	return t.call(ctx, "sendMessage", body, nil)
}

type update struct {
	UpdateID int64 `json:"update_id"`
	Message  *struct {
		Text string `json:"text"`
		Chat struct {
			ID int64 `json:"id"`
		} `json:"chat"`
		ReplyTo *struct {
			Text string `json:"text"`
		} `json:"reply_to_message"`
	} `json:"message"`
	Callback *struct {
		ID      string `json:"id"`
		Data    string `json:"data"`
		Message *struct {
			Text string `json:"text"`
			Chat struct {
				ID int64 `json:"id"`
			} `json:"chat"`
		} `json:"message"`
	} `json:"callback_query"`
}

// Replies long-polls getUpdates. Only the configured chat is heard; anything
// else is dropped.
func (t *Telegram) Replies(ctx context.Context) <-chan Reply {
	ch := make(chan Reply)
	go func() {
		defer close(ch)
		var offset int64
		for ctx.Err() == nil {
			var ups []update
			err := t.call(ctx, "getUpdates", map[string]any{"offset": offset, "timeout": 50, "allowed_updates": []string{"message", "callback_query"}}, &ups)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				if t.OnError != nil {
					t.OnError(err)
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(15 * time.Second):
				}
				continue
			}
			for _, u := range ups {
				offset = u.UpdateID + 1
				r, ok := t.toReply(ctx, u)
				if !ok {
					continue
				}
				select {
				case ch <- r:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return ch
}

func (t *Telegram) toReply(ctx context.Context, u update) (Reply, bool) {
	switch {
	case u.Message != nil:
		if u.Message.Chat.ID != t.ChatID {
			return Reply{}, false
		}
		r := Reply{Text: u.Message.Text}
		if u.Message.ReplyTo != nil {
			r.ReplyTo = u.Message.ReplyTo.Text
		}
		return r, true
	case u.Callback != nil:
		if u.Callback.Message == nil || u.Callback.Message.Chat.ID != t.ChatID {
			return Reply{}, false
		}
		_ = t.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": u.Callback.ID}, nil)
		return Reply{Data: u.Callback.Data, ReplyTo: u.Callback.Message.Text}, true
	}
	return Reply{}, false
}
