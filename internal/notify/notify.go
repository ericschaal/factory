// Package notify is the push channel to the lead: send a message, send one
// with options, receive replies. Telegram is the first adapter; Slack, email or
// desktop notifications would each be another.
package notify

import (
	"context"
	"regexp"
)

// Option is a reply button.
type Option struct {
	Label string
	Data  string // returned in Reply.Data when pressed
}

// Message is one outgoing message.
type Message struct {
	Text    string
	Options []Option
}

// Reply is one incoming message or button press from the lead.
type Reply struct {
	Text    string // the lead's words, or "" for a button
	ReplyTo string // text of the message being replied to, if any
	Data    string // button data, if a button was pressed
}

// Notifier sends to and hears from the lead.
type Notifier interface {
	Send(ctx context.Context, m Message) error
	// Replies delivers the lead's messages until ctx ends.
	Replies(ctx context.Context) <-chan Reply
}

// Noop drops messages: no channel is configured.
type Noop struct{}

func (Noop) Send(context.Context, Message) error { return nil }
func (Noop) Replies(ctx context.Context) <-chan Reply {
	ch := make(chan Reply)
	go func() { <-ctx.Done(); close(ch) }()
	return ch
}

// Every message about a bead starts with "[repo] bead-id", so a reply finds
// its bead from the replied-to text alone, with nothing stored.
var tagRE = regexp.MustCompile(`^\[([^\]\s]+)\] ([A-Za-z0-9][\w.-]*-[\w.]+)`)

// Tag returns the tag line prefix for a bead.
func Tag(repo, bead string) string { return "[" + repo + "] " + bead }

// ParseTag reads the repo and bead from a message that starts with a tag.
func ParseTag(s string) (repo, bead string, ok bool) {
	m := tagRE.FindStringSubmatch(s)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}
