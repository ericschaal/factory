package dispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
	"github.com/ericschaal/factory/internal/pipeline"
)

// answerData is a Telegram button's callback data for a question on bead in
// repo. It identifies the repo by an 8-byte hex key so the data stays inside
// Telegram's 64-byte limit whatever the repo is called.
func answerData(repo, bead, qid, choice string) string {
	return "ans|" + repoKey(repo) + "|" + bead + "|" + qid + "|" + choice
}

func repoKey(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:4])
}

// HandleReply acts on one message or button press from the lead.
func (d *Dispatcher) HandleReply(ctx context.Context, rep notify.Reply) {
	reply := func(s string) { d.send(ctx, notify.Message{Text: s}) }
	// about answers in the bead's thread.
	about := func(r *Repo, bead, s string) {
		d.send(ctx, notify.Message{Text: s, Thread: notify.Tag(r.Name, bead)})
	}
	if rep.Data != "" {
		p := strings.Split(rep.Data, "|")
		if len(p) == 3 && p[0] == "plan" {
			reply("Planning moved to the terminal: what a plan files goes to the Backlog, and refinement queues it; one that names a risk waits for your factory approve <id>.")
			return
		}
		if len(p) == 4 && p[0] == "ans" && d.repo(p[1]) != nil {
			// A button sent before questions had ids: which one it answers is unknown.
			about(d.repo(p[1]), p[2], notify.Tag(p[1], p[2])+": that button is from an older message; reply to this one with what to do.")
			return
		}
		if len(p) != 5 || p[0] != "ans" {
			return
		}
		r := d.repoByKey(p[1])
		if r == nil {
			return
		}
		id, qid, choice := p[2], p[3], p[4]
		switch choice {
		case "stop":
			about(r, id, d.stop(ctx, r, id, qid))
		case "more":
			d.more(ctx, r, id, qid)
		default: // "ok", or an option's letter from Tell me more
			about(r, id, d.choose(ctx, r, id, qid, choice))
		}
		return
	}
	text := strings.TrimSpace(rep.Text)
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return
	}
	cmd := fields[0]
	switch cmd {
	case "/status":
		reply(Status(ctx, d.Global(), d.Control, d.Repos, d.Now()))
		return
	case "/pause":
		reply(Pause(d.Control, d.Repos, true))
		return
	case "/resume":
		reply(Pause(d.Control, d.Repos, false))
		d.wake()
		return
	case "/drop":
		if name, bead, ok := notify.ParseTag(rep.ReplyTo); ok && d.repo(name) != nil {
			about(d.repo(name), bead, d.drop(ctx, d.repo(name), bead))
		} else {
			reply("Reply /drop to a message about a bead.")
		}
		return
	}
	if name, bead, ok := notify.ParseTag(rep.ReplyTo); ok && d.repo(name) != nil && text != "" {
		about(d.repo(name), bead, d.answer(ctx, d.repo(name), bead, text))
		return
	}
	// A new message (not a reply) is not planned here.
	if text != "" && rep.ReplyTo == "" && !strings.HasPrefix(text, "/") {
		reply("I plan only in the terminal now: run factory plan in the repo, and refinement queues the beads it files; one that names a risk waits for your factory approve <id>.")
	}
}

func (d *Dispatcher) repo(name string) *Repo {
	for _, r := range d.Repos {
		if r.Name == name {
			return r
		}
	}
	return nil
}

func (d *Dispatcher) repoByKey(key string) *Repo {
	for _, r := range d.Repos {
		if repoKey(r.Name) == key {
			return r
		}
	}
	return nil
}

// choose answers the bead's question with the option the lead pressed on
// Telegram (Choose), in Telegram's words.
func (d *Dispatcher) choose(ctx context.Context, r *Repo, id, qid, choice string) string {
	tag := notify.Tag(r.Name, id)
	step, msg, err := Choose(ctx, r, id, qid, choice)
	if err != nil {
		return fmt.Sprintf("%s: %v", tag, err)
	}
	if step == pipeline.ChoiceNote || step == pipeline.ChoiceNoted {
		return tag + ": " + msg + " Once you have, reply to this message, and the bead goes back to work with your words."
	}
	if step == pipeline.ChoiceAnswer || step == pipeline.ChoiceClose {
		d.wake()
	}
	return msg
}

// stop drops the bead from a Stop button, once it has checked that the bead
// still waits on the lead and the button is not stale.
func (d *Dispatcher) stop(ctx context.Context, r *Repo, id, qid string) string {
	if _, _, err := r.waiting(ctx, id, qid); err != nil {
		return fmt.Sprintf("%s: %v", notify.Tag(r.Name, id), err)
	}
	return d.drop(ctx, r, id)
}

// more is Tell me more: the question in full, with a button for each
// option. It changes nothing; the bead keeps waiting.
func (d *Dispatcher) more(ctx context.Context, r *Repo, id, qid string) {
	b, s, err := r.question(ctx, id, qid)
	if err != nil {
		d.send(ctx, notify.Message{Text: fmt.Sprintf("%s: %v", notify.Tag(r.Name, id), err), Thread: notify.Tag(r.Name, id)})
		return
	}
	q := s.Question
	n := notify.Notice{Kind: notify.Decision, Repo: r.Name, Bead: id, Title: b.Title, Line: q.Ask,
		Body: strings.Split(strings.TrimSpace(q.OptionsText()), "\n")}
	for i := range q.Options {
		l := string(rune('A' + i))
		n.Options = append(n.Options, notify.Option{Label: l, Data: answerData(r.Name, id, q.ID, l)})
	}
	n.Options = append(n.Options, notify.Option{Label: "Stop", Data: answerData(r.Name, id, q.ID, "stop")})
	d.send(ctx, n.Message())
}

func (d *Dispatcher) answer(ctx context.Context, r *Repo, id, text string) string {
	msg, err := Answer(ctx, r, id, text)
	if err != nil {
		return fmt.Sprintf("%s: %v", notify.Tag(r.Name, id), err)
	}
	d.wake()
	return msg
}

// Pause sets or clears the pause switch. Running agents finish their bead.
func Pause(ctrl config.ControlFile, repos []*Repo, on bool) string {
	if _, err := ctrl.Update(func(c *config.Control) {
		c.Paused = on
		if !on {
			c.Limits = nil // the lead knows the limit was reset
		}
	}); err != nil {
		return err.Error()
	}
	ev, msg := events.FactoryResumed, "Resumed: new runs start again."
	if on {
		ev, msg = events.FactoryPaused, "Paused: no new runs. Running agents finish their current bead."
	}
	for _, r := range repos {
		_ = r.Log.Add(events.Event{Event: ev, Detail: "by the lead"})
	}
	return msg
}
