// Package notify is the push channel to the lead: send a message, send one
// with options, receive replies. Telegram is the first adapter; Slack, email or
// desktop notifications would each be another.
package notify

import (
	"context"
	"html"
	"regexp"
	"strings"
	"time"
)

// Option is a reply button.
type Option struct {
	Label string
	Data  string // returned in Reply.Data when pressed
}

// Message is one outgoing message.
type Message struct {
	Text    string
	HTML    bool // Text is Telegram HTML: <b>, <i>, <a href>, and escaped text
	Options []Option
	// Thread groups messages about one thing, such as a bead's tag: an
	// adapter that can thread posts each one under the thread's first.
	Thread string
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

// RetryableError is a failed Send that may work when tried again later: the
// channel could not be reached or refused for now. The channel may already
// hold the message when its answer was lost, so a retry can show it twice.
type RetryableError struct {
	Err error
	// After is how long the channel asked to wait first; 0 when it did not say.
	After time.Duration
}

func (e *RetryableError) Error() string { return e.Err.Error() }
func (e *RetryableError) Unwrap() error { return e.Err }

// Noop drops messages: no channel is configured.
type Noop struct{}

func (Noop) Send(context.Context, Message) error { return nil }
func (Noop) Replies(ctx context.Context) <-chan Reply {
	ch := make(chan Reply)
	go func() { <-ctx.Done(); close(ch) }()
	return ch
}

// Kind is what a notice reports, and so whether the lead must act. Only
// these are pushed; everything else goes to the event log alone.
type Kind int

const (
	Decision     Kind = iota + 1 // the lead must choose
	Failed                       // the factory stopped on a bead and needs the lead
	ReadyToMerge                 // the PR waits for the lead's merge
	Merged                       // a result; nothing to do
	Digest                       // the daily summary
	Refined                      // a backlog refinement round's changes
	Dropped                      // the lead's drop is done; nothing to do
)

var heads = map[Kind]string{
	Decision:     "❓ Your call",
	Failed:       "🛑 Stuck",
	ReadyToMerge: "🟢 Ready to merge",
	Merged:       "✅ Merged",
	Digest:       "📋 Digest",
	Refined:      "🧹 Backlog",
	Dropped:      "🗑 Dropped",
}

// Notice is a message for the lead, read at a glance on a phone: the kind
// in bold and the title on the first line, linked to the PR, then a sentence
// or a few short lines.
type Notice struct {
	Kind       Kind
	Repo, Bead string   // the bead it is about; "" for none
	Title      string   // the bead's title, or what the notice covers
	Line       string   // what happened or the ask, in one sentence
	Body       []string // a few more short lines, such as a question's options
	Link       string   // the PR
	Options    []Option // reply buttons
}

// Message renders the notice as Telegram HTML. A notice about a bead ends
// with its tag, so a reply finds the bead.
func (n Notice) Message() Message {
	head := "<b>" + heads[n.Kind] + "</b>"
	if t := html.EscapeString(oneLine(n.Title)); t != "" {
		if strings.HasPrefix(n.Link, "https://") { // Telegram refuses the whole message for a bad link
			t = `<a href="` + html.EscapeString(n.Link) + `">` + t + "</a>"
		}
		head += " " + t
	}
	lines := []string{head}
	if n.Line != "" {
		lines = append(lines, html.EscapeString(oneLine(n.Line)))
	}
	for _, l := range n.Body {
		lines = append(lines, html.EscapeString(oneLine(l)))
	}
	var thread string
	if n.Bead != "" {
		thread = Tag(n.Repo, n.Bead)
		lines = append(lines, "<i>"+html.EscapeString(thread)+"</i>")
	}
	return Message{Text: strings.Join(lines, "\n"), HTML: true, Options: n.Options, Thread: thread}
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// A message about a bead carries its tag "[repo] bead-id": as its last line
// in notices, at its start in older messages and in replies to the lead. A
// reply finds its bead from the replied-to text alone, with nothing stored.
const tagPat = `\[([^\]\s]+)\] ([A-Za-z0-9][\w.-]*-[\w.]+)`

var (
	lastTagRE  = regexp.MustCompile(`\n` + tagPat + `$`)
	firstTagRE = regexp.MustCompile(`^` + tagPat)
)

// Tag returns the tag of a bead.
func Tag(repo, bead string) string { return "[" + repo + "] " + bead }

// ParseTag reads the repo and bead from a message's tag.
func ParseTag(s string) (repo, bead string, ok bool) {
	m := lastTagRE.FindStringSubmatch(s)
	if m == nil {
		m = firstTagRE.FindStringSubmatch(s)
	}
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}
