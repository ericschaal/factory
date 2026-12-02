package dispatch

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ericschaal/factory/internal/agent"
	"github.com/ericschaal/factory/internal/beads"
	"github.com/ericschaal/factory/internal/config"
	"github.com/ericschaal/factory/internal/events"
	"github.com/ericschaal/factory/internal/notify"
)

func answerData(repo, bead, choice string) string { return "ans|" + repo + "|" + bead + "|" + choice }

// HandleReply acts on one message or button press from the lead.
func (d *Dispatcher) HandleReply(ctx context.Context, rep notify.Reply) {
	reply := func(s string) { d.send(ctx, notify.Message{Text: s}) }
	if rep.Data != "" {
		p := strings.Split(rep.Data, "|")
		if len(p) != 4 || p[0] != "ans" {
			return
		}
		r := d.repo(p[1])
		if r == nil {
			return
		}
		switch p[3] {
		case "drop":
			reply(d.drop(ctx, r, p[2]))
		case "retry":
			reply(d.answer(ctx, r, p[2], "Retry."))
		default:
			reply(d.answer(ctx, r, p[2], "Go with "+p[3]+"."))
		}
		return
	}
	text := strings.TrimSpace(rep.Text)
	cmd := strings.Fields(text + " ")[0]
	switch cmd {
	case "/status":
		reply(Status(ctx, d.Global, d.Repos))
		return
	case "/pause":
		reply(Pause(d.Repos, true))
		return
	case "/resume":
		reply(Pause(d.Repos, false))
		return
	case "/drop":
		if name, bead, ok := notify.ParseTag(rep.ReplyTo); ok && d.repo(name) != nil {
			reply(d.drop(ctx, d.repo(name), bead))
		} else {
			reply("Reply /drop to a message about a bead.")
		}
		return
	}
	if name, bead, ok := notify.ParseTag(rep.ReplyTo); ok && d.repo(name) != nil && text != "" {
		reply(d.answer(ctx, d.repo(name), bead, text))
		return
	}
	// A new message (not a reply) is a planning request.
	if text != "" && rep.ReplyTo == "" && !strings.HasPrefix(text, "/") {
		d.plan(ctx, text)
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

func (d *Dispatcher) answer(ctx context.Context, r *Repo, id, text string) string {
	msg, err := Answer(ctx, r, id, text)
	if err != nil {
		return fmt.Sprintf("%s: %v", notify.Tag(r.Name, id), err)
	}
	return msg
}

// Answer comments the lead's answer and reopens the bead (also `factory answer`).
func Answer(ctx context.Context, r *Repo, id, text string) (string, error) {
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return "", err
	}
	if !b.Has(beads.NeedsHuman) {
		return "", fmt.Errorf("not waiting on you (status %s)", b.Status)
	}
	if err := r.BD.Comment(ctx, id, "", text); err != nil {
		return "", err
	}
	if err := r.BD.Update(ctx, id, "", beads.Update{Status: "open", Remove: []string{beads.NeedsHuman}}); err != nil {
		return "", err
	}
	_ = r.Log.Add(events.Event{Bead: id, Title: b.Title, Event: events.Answered, Detail: oneLine(text, 120)})
	return fmt.Sprintf("%s answered; back to work at %s.", notify.Tag(r.Name, id), b.Stage()), nil
}

func (d *Dispatcher) drop(ctx context.Context, r *Repo, id string) string {
	b, err := r.BD.Show(ctx, id)
	if err != nil {
		return err.Error()
	}
	if err := r.BD.Close(ctx, id, "", "Dropped by the lead"); err != nil {
		return err.Error()
	}
	_ = r.Log.Add(events.Event{Bead: id, Title: b.Title, Event: events.BeadClosed, Detail: "dropped"})
	return notify.Tag(r.Name, id) + " dropped."
}

// plan turns a free-text message into beads with a headless plan-beads run.
// With several repos the message starts with the repo name: "prysm: ...".
func (d *Dispatcher) plan(ctx context.Context, text string) {
	if len(d.Repos) == 0 {
		return
	}
	r := d.Repos[0]
	if len(d.Repos) > 1 {
		name, rest, ok := strings.Cut(text, ":")
		if r = d.repo(strings.TrimSpace(name)); !ok || r == nil {
			d.send(ctx, notify.Message{Text: "Which repo? Start the message with its name, like \"" + d.Repos[0].Name + ": add CSV export\"."})
			return
		}
		text = strings.TrimSpace(rest)
	}
	id := newID(runPrefix+"plan-", d.Now())
	run, err := d.Backend.Start(ctx, agent.Spec{
		Dir: r.Path, Model: r.Cfg.Models.Plan, Prompt: "/factory:plan-beads plan " + text,
		SessionID: newSessionID(), AllowedTools: []string{"Read", "Grep", "Glob", "Bash"},
		PluginDir: r.PluginDir, LogPath: logPath(r, id), PIDPath: pidPath(r, id),
	})
	if err != nil {
		d.send(ctx, notify.Message{Text: "Could not start planning: " + err.Error()})
		return
	}
	d.send(ctx, notify.Message{Text: "[" + r.Name + "] Planning: " + oneLine(text, 200)})
	go func() {
		res := run.Wait()
		msg := strings.TrimSpace(res.Text)
		if msg == "" {
			msg = "Planning ended with no reply. Log: " + logPath(r, id)
		}
		d.send(context.Background(), notify.Message{Text: "[" + r.Name + "] " + clip(msg, 3500)})
	}()
}

// Pause sets or clears the pause switch. Running agents finish their bead.
func Pause(repos []*Repo, on bool) string {
	if _, err := config.UpdateControl(func(c *config.Control) { c.Paused = on }); err != nil {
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

// Status describes live runs, the merge line, and what waits on the lead.
// It reads only beads and the control state, so the CLI and the bot share it.
func Status(ctx context.Context, g *config.Global, repos []*Repo) string {
	var b strings.Builder
	if c, err := config.LoadControl(); err == nil {
		state := "running"
		switch {
		case c.Paused:
			state = "paused"
		case !c.LimitUntil.IsZero() && time.Now().Before(c.LimitUntil):
			state = "usage limit until " + c.LimitUntil.Local().Format("Mon 15:04")
		}
		fmt.Fprintf(&b, "factory: %s, cap %d, auto-merge %v\n", state, c.Cap, g.AutoMerge)
	}
	for _, r := range repos {
		fmt.Fprintf(&b, "\n%s\n", r.Name)
		all, err := r.BD.List(ctx, "open,in_progress,blocked", "")
		if err != nil {
			fmt.Fprintf(&b, "  bd unavailable: %v\n", err)
			continue
		}
		rank := map[string]int{}
		for i, s := range pipelineStages {
			rank[s] = i // sorted high first: merge first, implement last
		}
		sort.SliceStable(all, func(i, j int) bool {
			if rank[all[i].Stage()] != rank[all[j].Stage()] {
				return rank[all[i].Stage()] > rank[all[j].Stage()]
			}
			return all[i].ID < all[j].ID
		})
		queued := 0
		for _, x := range all {
			stage := x.Stage()
			if !inPipeline(stage) {
				continue
			}
			state := statusWord(&x)
			pr := ""
			if h, err := r.BD.History(ctx, x.ID); err == nil {
				pr = h.PR()
			}
			if state == "waiting" && pr == "" {
				queued++ // not started: counted, not listed
				continue
			}
			fmt.Fprintf(&b, "  %-8s %-9s %-14s %q", strings.TrimPrefix(stage, "stage:"), state, x.ID, x.Title)
			if pr != "" {
				fmt.Fprintf(&b, "  %s", pr)
			}
			b.WriteString("\n")
		}
		if queued > 0 {
			fmt.Fprintf(&b, "  %d more bead(s) waiting to start\n", queued)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// statusWord says who holds a pipeline bead now: an agent run, the lead, or
// nobody (waiting for its stage's next step).
func statusWord(b *beads.Bead) string {
	switch {
	case b.Status == "in_progress" && strings.HasPrefix(b.Assignee, runPrefix):
		return "agent"
	case b.Status == "in_progress":
		return "held:" + b.Assignee
	case b.Has(beads.NeedsHuman):
		return "you"
	}
	return "waiting"
}
